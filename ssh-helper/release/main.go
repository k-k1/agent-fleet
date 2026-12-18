package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// keyEnv carries the signing seed. It is never a flag: arguments show up in process lists
// and in CI logs.
const keyEnv = "SSH_HELPER_RELEASE_KEY"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		if errors.Is(err, errNotNewer) {
			os.Exit(3) // not a failure: the workflow leaves the channel alone
		}
		os.Exit(1)
	}
}

const usage = `usage: release <command> [flags]
  keygen                          print a new key: "seed <b64>" and "pub <b64>"
  pubkey                          print the public key of $` + keyEnv + `
  ssh-key -pub B64                print the ssh-ed25519 body of a public key
  manifest -dir D -version V -base-url U -released T   write manifest.json and SHA256SUMS to D
  sign -dir D -pub B64            write manifest.json.sig and .sshsig (seed from $` + keyEnv + `)
  verify -dir D -pub B64          check the signatures and every file in D
  channel-ok -dir D -current D2 -pub B64   exit 0 only if D may replace the channel's current release (D2, may be empty)
  check-embedded -dir D -pub B64 -update-url U   every build in D carries the key, URL and version
  stamp -pub B64 -channel U -in F -out F   fill an installer's placeholders
`

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("dir", "", "release directory")
	version := fs.String("version", "", "semantic version")
	baseURL := fs.String("base-url", "", "https URL the files are served from")
	released := fs.String("released", "", "release time, RFC 3339")
	pub := fs.String("pub", "", "base64 raw public key")
	channel := fs.String("channel", "", "https URL of the channel")
	current := fs.String("current", "", "directory holding the channel's current files")
	updateURL := fs.String("update-url", "", "the updateURL baked into the builds")
	in := fs.String("in", "", "input file")
	out := fs.String("out", "", "output file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "keygen":
		p, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "seed %s\npub %s\n", base64.StdEncoding.EncodeToString(k.Seed()), base64.StdEncoding.EncodeToString(p))
	case "pubkey":
		k, err := ParseSeed(os.Getenv(keyEnv))
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey)))
	case "ssh-key":
		p, err := ParsePublic(*pub)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, SSHPublicBlob(p))
	case "manifest":
		return writeManifest(*dir, *version, *baseURL, *released)
	case "sign":
		return signDir(*dir, *pub)
	case "verify":
		return verifyDir(*dir, *pub)
	case "channel-ok":
		p, err := ParsePublic(*pub)
		if err != nil {
			return err
		}
		return CheckChannelUpdate(p, *dir, *current)
	case "check-embedded":
		b, err := os.ReadFile(filepath.Join(*dir, "manifest.json"))
		if err != nil {
			return err
		}
		m, err := ParseManifest(b)
		if err != nil {
			return err
		}
		return CheckEmbedded(*dir, m, strings.TrimSpace(*pub), *updateURL)
	case "stamp":
		p, err := ParsePublic(*pub)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(*in)
		if err != nil {
			return err
		}
		s, err := Stamp(string(b), p, *channel)
		if err != nil {
			return err
		}
		return os.WriteFile(*out, []byte(s), 0o644)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
	return nil
}

func writeManifest(dir, version, baseURL, released string) error {
	m, err := BuildManifest(dir, version, baseURL, released)
	if err != nil {
		return err
	}
	b, err := m.Marshal()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		return err
	}
	names := []string{"manifest.json"}
	for _, f := range m.Files {
		names = append(names, f.Name)
	}
	sums, err := SHA256SUMS(dir, names)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), sums, 0o644)
}

func signDir(dir, pubB64 string) error {
	k, err := ParseSeed(os.Getenv(keyEnv))
	if err != nil {
		return err
	}
	// The key in the secret and the key the installers and helpers carry are set in two
	// places; a mismatch would publish a release nobody can install.
	want, err := ParsePublic(pubB64)
	if err != nil {
		return err
	}
	if !k.Public().(ed25519.PublicKey).Equal(want) {
		return fmt.Errorf("$%s does not belong to the public key given with -pub", keyEnv)
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	if _, err := ParseManifest(b); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json.sig"), []byte(SignManifest(k, b)+"\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "manifest.json.sshsig"), SignSSH(k, b), 0o644)
}

func verifyDir(dir, pubB64 string) error {
	p, err := ParsePublic(pubB64)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(dir, "manifest.json.sig"))
	if err != nil {
		return err
	}
	if err := VerifyManifest(p, b, string(sig)); err != nil {
		return err
	}
	ssh, err := os.ReadFile(filepath.Join(dir, "manifest.json.sshsig"))
	if err != nil {
		return err
	}
	if err := VerifySSH(p, b, ssh); err != nil {
		return err
	}
	m, err := ParseManifest(b)
	if err != nil {
		return err
	}
	return m.CheckFiles(dir)
}
