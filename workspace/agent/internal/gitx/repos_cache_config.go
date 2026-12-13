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
	maxRepoConfigBytes = 1 << 20
	// The depth follows Git's limit. The file count also bounds wide include trees.
	maxRepoConfigFiles  = 32
	maxRepoIncludeDepth = 10
)

var (
	configHeader = regexp.MustCompile(`^\[([a-zA-Z0-9.-]+)(?:[ \t]+"(?:[^"\\]|\\.)*")?\][ \t]*(?:[#;].*)?$`)
	includePath  = regexp.MustCompile(`(?i)^path[ \t]*=[ \t]*(?:"([^"\\]+)"|([^ \t\r\v\f"\\#;]+))[ \t]*(?:[#;].*)?$`)
)

// repoConfigFingerprint follows ordinary local include.path directives. Git still reads
// the config for values and ordering. Only syntax we can resolve unambiguously is cacheable.
func repoConfigFingerprint(fp *fingerprint, gitDir, commonDir string) (text string, included, ok bool) {
	remaining := maxRepoConfigFiles
	text, included, ok = walkRepoConfig(fp, filepath.Join(commonDir, "config"), 0, &remaining)
	if ok && included {
		ok = usesRepositoryGitPaths() && watchEmptyLegacyRemotes(fp, gitDir) &&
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
		fp.add(path)
		entries, err := os.ReadDir(path)
		if len(entries) > 0 || (err != nil && !errors.Is(err, fs.ErrNotExist)) {
			return false
		}
	}
	return true
}

func walkRepoConfig(fp *fingerprint, path string, depth int, remaining *int) (text string, included, ok bool) {
	if depth > maxRepoIncludeDepth || *remaining == 0 {
		return "", false, false
	}
	*remaining = *remaining - 1
	info, err := os.Stat(path)
	if err != nil {
		if depth > 0 && errors.Is(err, fs.ErrNotExist) {
			// Git skips missing includes. When this file appears it may add more includes.
			fp.record(path, fileSig{})
			return "", false, true
		}
		return "", false, false
	}
	if !info.Mode().IsRegular() {
		return "", false, false
	}
	fp.record(path, fileSig{fi: info})
	body, ok := readSmallRegular(path, maxRepoConfigBytes)
	if !ok {
		return "", false, false
	}
	text = string(body)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "refstorage") || strings.Contains(lower, "worktreeconfig") {
		return "", false, false
	}
	if !strings.Contains(lower, "[include") {
		return text, false, true
	}
	return text, true, followRepoIncludes(fp, path, text, depth, remaining)
}

func followRepoIncludes(fp *fingerprint, path, text string, depth int, remaining *int) bool {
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
			if header == nil || strings.EqualFold(header[1], "includeif") {
				return false
			}
			inInclude = strings.EqualFold(header[1], "include")
			continue
		}
		if !inInclude {
			continue
		}
		match := includePath.FindStringSubmatch(line)
		if match == nil {
			return false
		}
		target := match[1] + match[2]
		if strings.HasPrefix(target, "~") || strings.HasPrefix(target, "%(prefix)") || strings.HasPrefix(target, ":(") {
			return false
		}
		if !filepath.IsAbs(target) {
			// Git resolves relative to the file that declares the include. Preserve ".."
			// after a symlink so it resolves against the same directory Git sees.
			dir, _ := filepath.Split(path)
			target = dir + target
		}
		if _, _, ok := walkRepoConfig(fp, target, depth+1, remaining); !ok {
			return false
		}
	}
	return true
}
