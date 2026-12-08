package intel

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// EnvVarNeed is an environment variable that the application reads in a way
// that fails hard when it is absent (os.environ["X"] raises KeyError). Only
// hard reads are reported: os.getenv("X") with a default is not a requirement.
type EnvVarNeed struct {
	Name     string `json:"name"`
	Evidence string `json:"evidence"`
	Service  string `json:"service"`
}

// SecretRisk is a repository file that looks like a committed credential. Only
// the path and the reason are recorded; the value is never stored or displayed.
type SecretRisk struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

var (
	pyHardEnvRe = regexp.MustCompile(`os\.environ\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\]`)
	// Credential shapes: AWS access key ids, GitHub tokens, private keys and
	// common provider secret prefixes. Matched to warn, never to leak.
	secretContentRes = map[string]*regexp.Regexp{
		"aws_access_key": regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
		"github_token":   regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`),
		"private_key":    regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----`),
		"openai_key":     regexp.MustCompile(`sk-[A-Za-z0-9]{32,}`),
		"slack_token":    regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	}
)

func scanEnvNeeds(root string, services []Service) []EnvVarNeed {
	seen := map[string]bool{}
	out := []EnvVarNeed{}
	for _, svc := range services {
		if svc.Language != "python" {
			continue
		}
		base := filepath.Join(root, svc.Path)
		count := 0
		_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != base && (ignoredDirs[strings.ToLower(d.Name())] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".py") || count >= 80 {
				return nil
			}
			body, err := readFileLimited(p, maxManifestSize)
			if err != nil {
				return nil
			}
			count++
			rel, _ := filepath.Rel(root, p)
			for _, m := range pyHardEnvRe.FindAllStringSubmatch(string(body), -1) {
				name := m[1]
				// Test-only and obviously local names are not deployment needs.
				if strings.HasPrefix(name, "CI_") || name == "HOME" || name == "PATH" {
					continue
				}
				if seen[name] {
					continue
				}
				seen[name] = true
				out = append(out, EnvVarNeed{Name: name, Evidence: path.Clean(rel) + `: os.environ["` + name + `"]`, Service: svc.Path})
			}
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func scanSecretRisks(root string, t *tree) []SecretRisk {
	out := []SecretRisk{}
	seen := map[string]bool{}
	add := func(rel, kind string) {
		key := rel + "|" + kind
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, SecretRisk{Path: rel, Kind: kind})
	}
	for _, dir := range t.sortedDirs() {
		for _, name := range t.dirs[dir] {
			rel := path.Join(dir, name)
			lower := strings.ToLower(name)
			switch {
			case lower == ".env" || strings.HasPrefix(lower, ".env.") && !strings.Contains(lower, "example") && !strings.Contains(lower, "sample") && !strings.Contains(lower, "template"):
				body, err := readFileLimited(filepath.Join(root, rel), maxManifestSize)
				if err == nil && hasNonEmptyValue(string(body)) {
					add(rel, "env_file_with_values")
				}
				continue
			case strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") || lower == "id_rsa":
				add(rel, "private_key_file")
				continue
			}
			switch strings.ToLower(path.Ext(name)) {
			case ".py", ".js", ".ts", ".go", ".json", ".yml", ".yaml", ".env", ".cfg", ".ini", "":
			default:
				continue
			}
			if t.files > 3000 && !strings.HasSuffix(lower, ".env") {
				// Large repositories: only inspect small configuration files so
				// inspection stays bounded.
				continue
			}
			body, err := readFileLimited(filepath.Join(root, rel), 128*1024)
			if err != nil {
				continue
			}
			text := string(body)
			for kind, re := range secretContentRes {
				if re.MatchString(text) {
					add(rel, kind)
					break
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Kind < out[j].Kind
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// hasNonEmptyValue reports whether a dotenv file assigns anything, without
// inspecting the values themselves.
func hasNonEmptyValue(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "="); i > 0 && strings.TrimSpace(line[i+1:]) != "" {
			return true
		}
	}
	return false
}
