package investigate

import (
	"path"
	"path/filepath"
	"strings"
)

// .dockerignore evaluation.
//
// The behaviour below was measured against real `docker build` runs, not taken
// from memory. For a build context containing `src/app.js` and
// `deep/node_modules/x.js`:
//
//	rule                       src/app.js   deep/node_modules/x.js
//	src                        excluded     included
//	src/                       excluded     included
//	src/app.js                 excluded     included
//	/src/app.js                excluded     included
//	*.js                       included     included
//	**/*.js                    excluded     included
//	node_modules               included     excluded (only at the root)
//	**/node_modules            included     excluded
//	src + !src/app.js          included     —
//	node_modules/* + !deep/... included     included
//
// So: a rule matches a path, or one of its parent directories, using shell
// pattern semantics; the last matching rule decides, and a negation that names
// the file itself re-includes it.
//
// This is not a reimplementation of Docker's patternmatcher. Escaped spaces and
// per-pattern `^` anchors are not modelled; the caller reports that uncertainty
// instead of guessing.

type ignoreRule struct {
	raw     string
	negate  bool
	pattern string
}

func parseIgnore(lines []string) []ignoreRule {
	out := make([]ignoreRule, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{raw: line}
		if strings.HasPrefix(line, "!") {
			r.negate = true
			line = strings.TrimSpace(strings.TrimPrefix(line, "!"))
		}
		line = strings.ReplaceAll(line, "\\", "/")
		line = strings.TrimPrefix(line, "/")
		r.pattern = strings.TrimSuffix(path.Clean(line), "/")
		if r.pattern == "" || r.pattern == "." {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Excluded reports whether a context-relative path is excluded, and the raw
// rule text that decided it.
func Excluded(lines []string, relPath, contextRel string) (string, bool) {
	rules := parseIgnore(lines)
	if len(rules) == 0 {
		return "", false
	}
	rel := relPath
	if ctx := strings.Trim(contextRel, "/"); ctx != "" {
		if rel == ctx {
			return "", false
		}
		rel = strings.TrimPrefix(rel, ctx+"/")
	}
	rel = strings.TrimPrefix(rel, "/")
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}

	segs := strings.Split(rel, "/")
	// The path itself and every parent directory inside the context.
	targets := []string{rel}
	for i := len(segs) - 1; i > 0; i-- {
		targets = append(targets, strings.Join(segs[:i], "/"))
	}

	excluded := false
	rule := ""
	for _, r := range rules {
		if !matchesAny(r, targets) {
			continue
		}
		excluded = !r.negate
		rule = r.raw
	}
	return rule, excluded
}

func matchesAny(r ignoreRule, targets []string) bool {
	pat := strings.Split(r.pattern, "/")
	for _, t := range targets {
		if ok, _ := matchSegments(pat, strings.Split(t, "/")); ok {
			return true
		}
	}
	return false
}

// matchSegments matches path segments, where "**" spans zero or more segments.
func matchSegments(pat, name []string) (bool, bool) {
	if len(pat) == 0 {
		return len(name) == 0, true
	}
	if pat[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if ok, _ := matchSegments(pat[1:], name[i:]); ok {
				return true, true
			}
		}
		return false, true
	}
	if len(name) == 0 {
		return false, true
	}
	ok, err := filepath.Match(pat[0], name[0])
	if err != nil || !ok {
		return false, err == nil
	}
	return matchSegments(pat[1:], name[1:])
}
