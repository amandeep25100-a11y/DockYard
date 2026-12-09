package investigate

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dockyard/dockyard/internal/diagnose"
)

// CheckPath resolves one referenced source path against the checkout and the
// build context and reports what it measured.
//
// Security rules, in order:
//   - a ".." segment is a traversal and is never resolved;
//   - an absolute host path is recorded, never read;
//   - a symlink is resolved and rejected when it leaves the checkout;
//   - only paths inside RepoRoot are ever examined.
func CheckPath(o Options, ignore []string, raw string) diagnose.PathEvidence {
	pe := diagnose.PathEvidence{Path: raw}
	src := strings.TrimSpace(raw)
	if src == "" {
		pe.Status = diagnose.StatusMissing
		pe.Detail = "the instruction names no source path"
		return pe
	}
	slashed := strings.ReplaceAll(src, "\\", "/")
	if filepath.VolumeName(src) != "" || strings.HasPrefix(slashed, "//") {
		pe.Status = diagnose.StatusAbsolute
		pe.Detail = "the instruction names an absolute host path"
		return pe
	}
	// Docker treats a leading slash as relative to the build context, so it is
	// stripped here too. A ".." segment is not: it is reported as a traversal.
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			pe.Status = diagnose.StatusTraversal
			pe.Detail = "the path tries to leave the build context"
			return pe
		}
	}
	clean := path.Clean(strings.TrimPrefix(slashed, "/"))
	if clean == "." {
		clean = "."
	}
	pe.Resolved = clean
	if ctx := strings.Trim(o.ContextRel, "/"); ctx != "" && clean != "." {
		pe.Resolved = path.Join(ctx, clean)
	} else if clean == "." {
		pe.Resolved = ctx
	}

	full := filepath.Join(o.RepoRoot, filepath.FromSlash(pe.Resolved))
	info, err := os.Lstat(full)
	if err != nil {
		classifyAbsent(o, clean, &pe)
		return pe
	}

	// A symlink is only accepted when it resolves inside the checkout.
	if info.Mode()&os.ModeSymlink != 0 {
		target, lerr := filepath.EvalSymlinks(full)
		if lerr != nil {
			pe.Status = diagnose.StatusBrokenSymlink
			pe.Detail = "the symlink points at a path that does not exist"
			return pe
		}
		if !insideRoot(o.RepoRoot, target) {
			pe.Status = diagnose.StatusSymlinkEscape
			pe.Detail = "the symlink resolves outside the checkout"
			return pe
		}
		rel, rerr := filepath.Rel(o.RepoRoot, target)
		if rerr != nil || !insideRoot(o.RepoRoot, target) {
			pe.Status = diagnose.StatusSymlinkEscape
			pe.Detail = "the symlink could not be resolved inside the checkout"
			return pe
		}
		rel = filepath.ToSlash(rel)
		if ctx := strings.Trim(o.ContextRel, "/"); ctx != "" && rel != ctx && !strings.HasPrefix(rel, ctx+"/") {
			pe.Status = diagnose.StatusOutsideCtx
			pe.ActualPath = rel
			pe.Detail = "the symlink target is outside the build context"
			return pe
		}
		pe.Detail = "symlink resolves to " + rel
	}

	// The file exists. An ignore rule still hides it from Docker.
	if rule, excluded := Excluded(ignore, pe.Resolved, o.ContextRel); excluded {
		pe.Status = diagnose.StatusIgnored
		pe.IgnoreRule = rule
		pe.Detail = "present in the checkout but not sent to the build context"
		return pe
	}
	if info.IsDir() {
		pe.Status = diagnose.StatusPresentDir
		pe.Detail = "directory exists inside the build context"
		return pe
	}
	pe.Status = diagnose.StatusPresent
	pe.Detail = "file exists inside the build context"
	return pe
}

// classifyAbsent explains a path that is not at its resolved location: a
// capitalisation difference, a copy elsewhere in the checkout, or nothing.
func classifyAbsent(o Options, clean string, pe *diagnose.PathEvidence) {
	idx := indexRepo(o.RepoRoot)
	wantLower := strings.ToLower(pe.Resolved)
	for _, rel := range idx {
		if strings.ToLower(rel) == wantLower {
			pe.Status = diagnose.StatusCaseMismatch
			pe.ActualPath = rel
			pe.Detail = "a file with this spelling under a different case exists"
			return
		}
	}
	// The same relative path inside another directory of the checkout: the file
	// exists, the context does not include it.
	if clean != "." {
		best := ""
		for _, rel := range idx {
			if rel == clean || strings.HasSuffix(rel, "/"+clean) {
				if best == "" || strings.Count(rel, "/") < strings.Count(best, "/") {
					best = rel
				}
			}
		}
		if best != "" {
			pe.Status = diagnose.StatusOutsideCtx
			pe.ActualPath = best
			pe.Detail = "the path exists in the repository but not inside the build context"
			return
		}
	}
	pe.Status = diagnose.StatusMissing
	pe.Detail = "the path does not exist anywhere in the checkout"
}

// indexRepo lists repository-relative file paths, bounded and deterministic.
// It skips vendored and generated directories, and it never follows symlinks.
func indexRepo(root string) []string {
	out := []string{}
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skippedDirs[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		n++
		if n > indexLimit {
			return filepath.SkipAll
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	return out
}

func insideRoot(root, target string) bool {
	absRoot, err1 := filepath.Abs(root)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}

// ignoreLines reads the .dockerignore at the root of the build context. Docker
// only reads the ignore file at the context root; a .dockerignore elsewhere in
// the repository has no effect on this build, and neither does one at the
// repository root when the context is a subdirectory.
func ignoreLines(repoRoot, contextRel string) ([]string, error) {
	name := filepath.Join(repoRoot, filepath.FromSlash(contextRel), ".dockerignore")
	body, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out, nil
}
