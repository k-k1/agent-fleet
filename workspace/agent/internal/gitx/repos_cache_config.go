package gitx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxGitConfigBytes = 1 << 20
	// The depth follows Git's limit. The file count also bounds wide include trees.
	maxGitConfigFiles  = 32
	maxGitIncludeDepth = 10
)

var (
	configHeader = regexp.MustCompile(`^\[([a-zA-Z0-9.-]+)(?:[ \t]+"((?:[^"\\]|\\.)*)")?\][ \t]*(?:[#;].*)?$`)
	configValue  = regexp.MustCompile(`^[ \t]*(?:"([^"\\]+)"|([^ \t\r\v\f"\\#;]+))[ \t]*(?:[#;].*)?$`)
)

// repoConfigFingerprint follows ordinary local include.path directives. Git still reads
// the config for values and ordering. Only syntax we can resolve unambiguously is cacheable.
func repoConfigFingerprint(fp *fingerprint, gitDir, commonDir string) (text string, included, ok bool) {
	remaining := maxGitConfigFiles
	text, included, ok = walkGitConfig(fp, filepath.Join(commonDir, "config"), false, 0, &remaining)
	if ok {
		ok = watchEmptyLegacyRemotes(fp, gitDir) &&
			(gitDir == commonDir || watchEmptyLegacyRemotes(fp, commonDir))
	}
	return text, included, ok
}

// Git can read remote URLs and refspecs from these directories even with no
// corresponding entry in any config file. An empty branches directory is common
// because it is in Git's default init template.
func watchEmptyLegacyRemotes(fp *fingerprint, dir string) bool {
	for _, name := range []string{"remotes", "branches"} {
		path := filepath.Join(dir, name)
		fi, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			fp.record(path, fileSig{})
			continue
		}
		if err != nil || !fi.IsDir() {
			return false
		}
		fp.record(path, fileSig{fi: fi})
		entries, err := os.ReadDir(path)
		if len(entries) > 0 || err != nil {
			return false
		}
	}
	return true
}

func walkGitConfig(fp *fingerprint, path string, optional bool, depth int, remaining *int) (text string, included, ok bool) {
	if depth > maxGitIncludeDepth || *remaining == 0 {
		return "", false, false
	}
	*remaining = *remaining - 1
	info, err := os.Stat(path)
	if err != nil {
		if optional && errors.Is(err, fs.ErrNotExist) {
			fp.record(path, fileSig{include: depth > 0})
			return "", false, true
		}
		return "", false, false
	}
	if !info.Mode().IsRegular() {
		return "", false, false
	}
	fp.record(path, fileSig{fi: info})
	body, ok := readSmallRegular(path, maxGitConfigBytes)
	if !ok {
		return "", false, false
	}
	text = string(body)
	lower := strings.ToLower(text)
	if unsupportedConfigLayout(lower) {
		return text, false, false
	}
	if !strings.Contains(lower, "[include") {
		return text, false, true
	}
	return text, true, followGitIncludes(fp, path, text, depth, remaining)
}

func unsupportedConfigLayout(lower string) bool {
	return strings.Contains(lower, "refstorage") || strings.Contains(lower, "worktreeconfig")
}

func followGitIncludes(fp *fingerprint, path, text string, depth int, remaining *int) bool {
	var inInclude bool
	for _, raw := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		line := strings.Trim(raw, " \t\r\v\f")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		// Continuations or inline settings can hide the start or the end of an include.
		if strings.HasSuffix(line, `\`) || strings.ContainsRune(line, 0) {
			return false
		}
		if strings.HasPrefix(line, "[") {
			header := configHeader.FindStringSubmatch(line)
			if header == nil || strings.HasPrefix(strings.ToLower(header[1]), "includeif") {
				return false
			}
			inInclude = strings.EqualFold(header[1], "include")
			continue
		}
		if !inInclude {
			continue
		}
		key, raw, found := strings.Cut(line, "=")
		target, ok := simpleConfigValue(raw)
		if !found || !strings.EqualFold(strings.TrimSpace(key), "path") || !ok {
			return false
		}
		if rest, found := strings.CutPrefix(target, "~/"); found {
			home := homeDir()
			if !filepath.IsAbs(home) {
				return false
			}
			target = home + "/" + rest
		} else if strings.HasPrefix(target, "~") || strings.HasPrefix(target, "%(prefix)") || strings.HasPrefix(target, ":(") {
			return false
		}
		if !filepath.IsAbs(target) {
			// Git resolves relative to the file that declares the include. Preserve ".."
			// after a symlink so it resolves against the same directory Git sees.
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		if _, _, ok := walkGitConfig(fp, target, true, depth+1, remaining); !ok {
			return false
		}
	}
	return true
}

func simpleConfigValue(raw string) (string, bool) {
	match := configValue.FindStringSubmatch(raw)
	if match == nil {
		return "", false
	}
	return match[1] + match[2], true
}
