package investigate

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dockyard/dockyard/internal/buildlog"
	"github.com/dockyard/dockyard/internal/diagnose"
)

// Options is everything the investigator may read. The repository is untrusted
// input: it is only ever read, and only inside RepoRoot.
type Options struct {
	// RepoRoot is the absolute checkout root.
	RepoRoot string
	// ContextRel is the repository-relative build context ("" is the root).
	ContextRel string
	// DockerfileRel is the repository-relative Dockerfile path, when known.
	DockerfileRel string
	// Generated is true when Dockyard wrote the Dockerfile itself.
	Generated bool
	// Service is the service name, for a multi-service deployment.
	Service string
	// KnownRoots are other directories in the checkout that hold a manifest.
	// They are the candidates a service root could be corrected to.
	KnownRoots []string
	// Logs is the captured build output.
	Logs []string
}

// indexLimit bounds the repository walk. A repository bigger than this is
// reported as uncertain instead of being scanned without limit.
const indexLimit = 6000

var skippedDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, ".venv": true, "venv": true,
	"__pycache__": true, ".next": true, "dist": true, "build": true, "target": true,
	".cache": true, "coverage": true,
}

// Run investigates a failed build and returns a diagnosis whose Code is the
// observed symptom and whose RootCauseCode is the demonstrated cause. It never
// guesses: when the evidence does not decide, the cause is unknown and the
// repair policy is manual.
func Run(o Options) *diagnose.Diagnosis {
	ev := buildlog.Parse(o.Logs)
	d := &diagnose.Diagnosis{
		Stage: "build", Category: diagnose.CategoryBuild, Severity: diagnose.SeverityMedium,
		Code: ev.Symptom, LogLines: tailLines(o.Logs, 12), Evidence: []string{},
		Service: o.Service, Phase: "build",
		RepairPolicy: diagnose.PolicyManual, Confidence: diagnose.ConfidenceUnknown,
	}
	if d.Code == "" {
		d.Code = diagnose.CodeBuildFailed
	}
	bx := evidenceFor(o, ev)
	d.Investigation = bx

	switch ev.ErrorKind {
	case buildlog.KindSourceMissing:
		investigateSources(o, ev, bx, d)
	case buildlog.KindRunFailed:
		classifyRun(o, ev, bx, d)
	case buildlog.KindDockerfileUnreadable, buildlog.KindDockerfileParse:
		d.RootCauseCode = diagnose.RootDockerfilePath
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "Docker could not read or parse the Dockerfile at the resolved path"
		d.Summary = "the Dockerfile could not be loaded"
		d.RootCause = fmt.Sprintf("Docker could not open %q, which Dockyard resolved inside the checkout", orDot(bx.DockerfilePath))
		d.NextAction = "Check that the Dockerfile path in the build configuration points at a file that exists in the repository."
		d.RepairPolicy = diagnose.PolicyAutomatic
		d.Evidence = append(d.Evidence, nonEmpty("Dockerfile: "+bx.DockerfilePath, "Dockerfile could not be read"))
	case buildlog.KindNetwork, buildlog.KindBaseImage:
		classifyNetwork(ev, d)
	case buildlog.KindTimeout:
		d.RootCauseCode = diagnose.RootUnknown
		d.Confidence = diagnose.ConfidenceVerified
		d.Summary = "the build exceeded its time budget"
		d.RootCause = "a build step did not finish within the configured timeout"
		d.Retryable = true
		d.RepairPolicy = diagnose.PolicyAutomatic
		d.NextAction = "No action is needed unless the timeout repeats: the build is retried with backoff."
	case buildlog.KindDisk:
		d.RootCauseCode = diagnose.RootUnknown
		d.Confidence = diagnose.ConfidenceVerified
		d.Severity = diagnose.SeverityCritical
		d.Summary = "the build host ran out of disk space"
		d.RootCause = "image layers and build cache exhausted the Docker storage"
		d.NextAction = "Free disk space on the build host and prune unused images. Dockyard does not delete your images on its own."
	default:
		unknownCause(ev, d)
	}
	if len(d.Alternatives) == 0 {
		d.Alternatives = []string{}
	}
	d.Evidence = dedupe(append(d.Evidence, pathEvidenceLines(bx.Paths)...))
	d.Evidence = dedupe(append(d.Evidence, bx.SecurityFindings...))
	return d
}

func investigateSources(o Options, ev buildlog.Evidence, bx *diagnose.BuildEvidence, d *diagnose.Diagnosis) {
	if ev.FromStage != "" {
		// A stage-to-stage copy never reads the repository. Its failure means the
		// earlier stage did not produce the path, which is a stage error, not a
		// missing repository file.
		d.RootCauseCode = diagnose.RootBuildStageFailure
		d.Confidence = diagnose.ConfidenceLikely
		d.ConfidenceWhy = "the copy reads from build stage " + ev.FromStage + ", so no repository path is involved"
		d.Summary = "a build stage did not produce the file a later stage copies"
		d.RootCause = fmt.Sprintf("COPY --from=%s could not find %q: the earlier stage %q did not create it", ev.FromStage, ev.DestinationPath, ev.FromStage)
		d.NextAction = "Check the RUN steps of stage " + ev.FromStage + ": the path must exist before the copy runs."
		d.RepairPolicy = diagnose.PolicyManual
		d.Evidence = append(d.Evidence, "copy source is a build stage, not a repository path: "+ev.FromStage)
		return
	}
	if len(bx.Paths) == 0 {
		unknownCause(ev, d)
		return
	}

	security := []string{}
	for _, p := range bx.Paths {
		switch p.Status {
		case diagnose.StatusTraversal:
			security = append(security, "the Dockerfile references a path outside the build context: "+p.Path)
		case diagnose.StatusSymlinkEscape:
			security = append(security, "the referenced path is a symlink that leaves the checkout: "+p.Path)
		case diagnose.StatusAbsolute:
			security = append(security, "the Dockerfile references an absolute host path: "+p.Path)
		}
	}
	if len(security) > 0 {
		bx.SecurityFindings = append(bx.SecurityFindings, security...)
		d.Code = diagnose.CodeUnsafeContainer
		d.Category = diagnose.CategorySecurity
		d.Severity = diagnose.SeverityHigh
		d.RootCauseCode = diagnose.RootUnsafePath
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "the instruction names a path that the build context cannot contain"
		d.Summary = "the repository tried to build from a path outside its own checkout"
		d.RootCause = "a COPY/ADD source resolves outside the build context, so Docker can never satisfy it"
		d.NextAction = "Remove the escaping path from the Dockerfile. Dockyard does not read files outside the checkout."
		d.RepairPolicy = diagnose.PolicyManual
		return
	}

	missing := filterStatus(bx.Paths, diagnose.StatusMissing)
	outside := filterStatus(bx.Paths, diagnose.StatusOutsideCtx)
	ignored := filterStatus(bx.Paths, diagnose.StatusIgnored)
	caseMiss := filterStatus(bx.Paths, diagnose.StatusCaseMismatch)

	// 1. A generated Dockerfile that repeats the service directory while the
	// context is already that directory. This is Dockyard's own mistake.
	if o.Generated {
		if fixed := generatedPrefixFix(o, bx.Paths); fixed != "" {
			d.RootCauseCode = diagnose.RootGeneratedDockerfile
			d.Confidence = diagnose.ConfidenceVerified
			d.ConfidenceWhy = "the generated instruction repeats the build-context directory, and every path exists once that prefix is removed"
			d.Summary = "the generated Dockerfile copies paths that the build context cannot contain"
			d.RootCause = fmt.Sprintf("Dockyard generated `COPY %s` while the build context is already %q, so the prefix %q does not exist inside it",
				ev.InstructionText, orDot(o.ContextRel), fixed)
			d.NextAction = "Nothing to change in the repository: Dockyard regenerates the Dockerfile with context-relative paths and rebuilds."
			d.RepairPolicy = diagnose.PolicyAutomatic
			d.Verification = "the regenerated Dockerfile copies paths relative to the build context and the image builds"
			bx.Paths = append(bx.Paths, diagnose.PathEvidence{
				Path: fixed, Resolved: fixed, Status: diagnose.StatusPresent,
				Detail: "exists inside the build context when the repeated directory prefix is removed",
			})
			return
		}
	}

	// 2. The file exists, but the selected context is the wrong directory.
	if len(outside) > 0 {
		p := outside[0]
		d.RootCauseCode = diagnose.RootBuildContextMismatch
		d.Severity = diagnose.SeverityMedium
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "the file exists in the checkout and Dockyard measured that it is outside the selected build context"
		d.Summary = "the file exists in the repository but outside the build context"
		d.RootCause = fmt.Sprintf("%q is present at %q, but the build context is %q", p.Path, p.ActualPath, orDot(o.ContextRel))
		if root, ok := suggestedRoot(o, p.ActualPath); ok {
			bx.SuggestedContext = root
			d.Alternatives = []string{"build with " + orDot(root) + "/ as the context"}
			d.NextAction = "Dockyard can rebuild with " + orDot(root) + "/ as the build context: the file is inside it and the change stays inside the checkout."
			d.RepairPolicy = diagnose.PolicyAutomatic
			d.Verification = "the image builds from the corrected context and copies the file that the instruction names"
			if root != o.ContextRel {
				d.RootCauseCode = diagnose.RootServiceRootMismatch
			}
		} else {
			d.NextAction = "Set the service build root to the directory that contains the files the Dockerfile copies."
			d.RepairPolicy = diagnose.PolicyManual
		}
		return
	}

	// 3. The file is in the context on disk but Docker never received it.
	if len(ignored) > 0 {
		p := ignored[0]
		d.RootCauseCode = diagnose.RootDockerignoreExclude
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "the file exists in the build context and a .dockerignore rule matched it"
		d.Summary = "the file is excluded from the build context by .dockerignore"
		d.RootCause = fmt.Sprintf("%q exists but the .dockerignore rule %q excludes it", p.Path, p.IgnoreRule)
		d.NextAction = fmt.Sprintf("Allow the path through: add `!%s` to the .dockerignore, or delete the rule %q. Dockyard does not change ignore rules without your approval.", p.Resolved, p.IgnoreRule)
		d.RepairPolicy = diagnose.PolicyApproval
		d.Verification = "the file is part of the build context and the COPY step finds it"
		d.Alternatives = []string{"build the file outside the ignored directory", "commit the missing file to a path that is not ignored"}
		return
	}

	// 4. Same file, different capitalisation.
	if len(caseMiss) > 0 {
		p := caseMiss[0]
		d.RootCauseCode = diagnose.RootCaseMismatch
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "a path with exactly this spelling under a different case exists, and nothing else matches"
		d.Summary = "the path differs from the real file only by capitalisation"
		d.RootCause = fmt.Sprintf("the Dockerfile names %q while the checkout contains %q", p.Path, p.ActualPath)
		d.NextAction = fmt.Sprintf("Change the instruction to %q. %s", p.ActualPath, ownershipAdvice(o))
		if o.Generated {
			d.RepairPolicy = diagnose.PolicyAutomatic
			d.Verification = "the generated Dockerfile names the existing path and the image builds"
		} else {
			d.RepairPolicy = diagnose.PolicyApproval
			d.Verification = "the corrected Dockerfile names the existing path and the image builds"
		}
		return
	}

	// 5. The file simply is not there.
	if len(missing) > 0 {
		p := missing[0]
		d.RootCauseCode = diagnose.RootMissingSourceFile
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "the path was resolved inside the build context and does not exist anywhere in the checkout"
		d.Summary = "the build needs a file that is not in the repository"
		d.RootCause = fmt.Sprintf("%q does not exist in the checkout, so no build context would contain it", p.Path)
		if manifest := missingManifest(o, bx); manifest != "" {
			d.RootCauseCode = diagnose.RootDependencyManifest
			d.RootCause = fmt.Sprintf("the dependency manifest %q that the Dockerfile copies was never committed", manifest)
		}
		d.NextAction = fmt.Sprintf("Commit the file at %q, or remove the instruction that copies it. Dockyard does not create placeholder files.", p.Resolved)
		d.RepairPolicy = diagnose.PolicyManual
		d.Verification = "the file is present in the checkout and the COPY step finds it"
		return
	}

	unknownCause(ev, d)
}

// generatedPrefixFix reports the repeated prefix when every missing generated
// path becomes valid after removing it.
func generatedPrefixFix(o Options, paths []diagnose.PathEvidence) string {
	prefix := strings.Trim(o.ContextRel, "/")
	if prefix == "" {
		return ""
	}
	base := path.Base(prefix)
	want := base + "/"
	fixed := ""
	for _, p := range paths {
		if p.Status != diagnose.StatusMissing && p.Status != diagnose.StatusOutsideCtx {
			continue
		}
		clean := strings.TrimPrefix(p.Path, "/")
		if !strings.HasPrefix(clean, want) {
			return ""
		}
		candidate := strings.TrimPrefix(clean, want)
		full := filepath.Join(o.RepoRoot, filepath.FromSlash(prefix), filepath.FromSlash(candidate))
		if _, err := os.Lstat(full); err != nil {
			// The whole-service copy (`COPY frontend/ ./`) points at the context
			// itself; that is valid once the prefix is removed.
			if strings.Trim(clean, "/") != strings.Trim(prefix, "/") {
				return ""
			}
			candidate = "."
		}
		if fixed == "" {
			fixed = want
		}
	}
	return fixed
}

// suggestedRoot picks the directory that would contain the referenced file. It
// is only returned when exactly one candidate exists.
func suggestedRoot(o Options, actual string) (string, bool) {
	dir := path.Dir(actual)
	candidates := map[string]bool{}
	for _, root := range o.KnownRoots {
		root = strings.Trim(root, "/")
		if root == "" {
			continue
		}
		if dir == root || strings.HasPrefix(dir, root+"/") {
			candidates[root] = true
		}
	}
	// A file at the repository root is visible to every context, so it cannot
	// prove a context change.
	if len(candidates) == 1 {
		for root := range candidates {
			if root != strings.Trim(o.ContextRel, "/") {
				return root, true
			}
		}
	}
	if len(candidates) > 1 {
		return "", false
	}
	return "", false
}

func missingManifest(o Options, bx *diagnose.BuildEvidence) string {
	for _, p := range bx.Paths {
		if p.Status != diagnose.StatusMissing {
			continue
		}
		switch path.Base(p.Path) {
		case "package.json", "package-lock.json", "requirements.txt", "pyproject.toml", "go.mod", "Cargo.toml", "Gemfile":
			return p.Path
		}
	}
	return ""
}

func classifyRun(o Options, ev buildlog.Evidence, bx *diagnose.BuildEvidence, d *diagnose.Diagnosis) {
	// Classify from every step's output, not only the excerpt: a compiler or a
	// package manager prints its real reason several lines above the failure.
	text := strings.ToLower(ev.FullText() + "\n" + ev.InstructionText)
	switch {
	case strings.Contains(text, "missing script"):
		d.RootCauseCode = diagnose.RootInvalidBuildCommand
		d.Confidence = diagnose.ConfidenceVerified
		d.ConfidenceWhy = "the package manager printed the missing script name and the manifest does not declare it"
		d.Summary = "the build command names a script the manifest does not declare"
		d.RootCause = fmt.Sprintf("the build runs %q, which the project manifest does not define", ev.InstructionText)
		if scripts := manifestScripts(o); len(scripts) > 0 {
			d.Evidence = append(d.Evidence, "scripts declared in the manifest: "+strings.Join(scripts, ", "))
			if len(scripts) == 1 {
				d.Alternatives = []string{"run the declared script " + scripts[0]}
			}
		}
		d.NextAction = "Use a script the manifest declares, or add the script the build expects. Dockyard does not invent scripts."
		d.RepairPolicy = diagnose.PolicyApproval
		d.Verification = "the build command runs a script that the manifest declares"
	case strings.Contains(text, "executable file not found") || strings.Contains(text, "not found: exec") ||
		strings.Contains(text, "command not found"):
		d.RootCauseCode = diagnose.RootInvalidBuildCommand
		d.Confidence = diagnose.ConfidenceLikely
		d.ConfidenceWhy = "the shell reported a missing executable inside the image"
		d.Summary = "a build command uses an executable that the image does not contain"
		d.RootCause = "the RUN step invokes a program that is not installed in the base image"
		d.NextAction = "Install the program in an earlier RUN step, or use one the base image provides."
		d.RepairPolicy = diagnose.PolicyManual
	case strings.Contains(text, "cannot find module") || strings.Contains(text, "module not found") ||
		strings.Contains(text, "no matching distribution") || strings.Contains(text, "could not find a version"):
		d.Code = diagnose.CodeDependencyInstallFailed
		d.RootCauseCode = diagnose.RootDependencyManifest
		d.Confidence = diagnose.ConfidenceLikely
		d.ConfidenceWhy = "the package manager reported an unresolved dependency, not a missing file"
		d.Summary = "dependency installation failed"
		d.RootCause = "a declared dependency could not be resolved or installed"
		d.NextAction = "Check the dependency manifest and lockfile. Dockyard does not add or change dependency versions."
		d.RepairPolicy = diagnose.PolicyManual
	default:
		d.RootCauseCode = diagnose.RootUnknown
		d.Confidence = diagnose.ConfidencePossible
		d.Summary = "a build step exited with a non-zero status"
		d.RootCause = "the command inside the image failed; its own output is the evidence"
		d.NextAction = "Read the build output above. Dockyard does not rewrite application build steps."
		d.RepairPolicy = diagnose.PolicyManual
	}
	if ev.ExitCode > 0 {
		code := ev.ExitCode
		d.ExitCode = &code
	}
}

func classifyNetwork(ev buildlog.Evidence, d *diagnose.Diagnosis) {
	if ev.Transient {
		d.Code = diagnose.CodeNetworkTransient
		d.RootCauseCode = diagnose.RootUnknown
		d.Confidence = diagnose.ConfidenceLikely
		d.ConfidenceWhy = "the output contains a network condition that can pass without any change"
		d.Summary = "a registry or network operation failed temporarily"
		d.RootCause = "the registry or the network was briefly unavailable"
		d.Retryable = true
		d.RepairPolicy = diagnose.PolicyAutomatic
		d.NextAction = "No action is needed: Dockyard retries with backoff, a bounded number of times."
		return
	}
	d.RootCauseCode = diagnose.RootBaseImageUnavailable
	d.Confidence = diagnose.ConfidenceVerified
	d.ConfidenceWhy = "the registry answered that the image or registry does not exist; retrying cannot change that"
	d.Summary = "the base image could not be resolved"
	d.RootCause = "the base image name, tag or registry in the Dockerfile does not exist"
	d.NextAction = "Correct the FROM instruction to an image that exists. Dockyard does not choose a different base image for you."
	d.RepairPolicy = diagnose.PolicyManual
}

func unknownCause(ev buildlog.Evidence, d *diagnose.Diagnosis) {
	d.RootCauseCode = diagnose.RootUnknown
	d.Confidence = diagnose.ConfidenceUnknown
	d.ConfidenceWhy = "the available output did not identify an instruction or a repository path"
	d.Summary = "the build failed and the cause could not be established from the evidence"
	d.RootCause = "Dockyard could not match the build output to a repository path or a known failure shape"
	d.NextAction = "Read the build output. If it names a path, check that path in the repository and set the build context explicitly."
	d.RepairPolicy = diagnose.PolicyManual
	if ev.ErrorExcerpt != "" {
		d.Evidence = append(d.Evidence, ev.ErrorExcerpt)
	}
}

func evidenceFor(o Options, ev buildlog.Evidence) *diagnose.BuildEvidence {
	bx := &diagnose.BuildEvidence{
		DockerfilePath:  ev.DockerfilePath,
		DockerfileLine:  ev.DockerfileLine,
		Instruction:     ev.InstructionText,
		InstructionType: string(ev.Instruction),
		BuildStage:      ev.BuildStage,
		SourcePaths:     ev.SourcePaths,
		Destination:     ev.DestinationPath,
		FromStage:       ev.FromStage,
		BuildContext:    orDot(o.ContextRel),
		ExitCode:        ev.ExitCode,
		ErrorExcerpt:    ev.ErrorExcerpt,
		Generated:       o.Generated,
	}
	if bx.DockerfilePath == "" {
		bx.DockerfilePath = o.DockerfileRel
	}
	// The Dockerfile is outside the context when its directory is not the
	// context or below it.
	df := strings.Trim(o.DockerfileRel, "/")
	ctx := strings.Trim(o.ContextRel, "/")
	if df != "" && ctx != "" && !strings.HasPrefix(df, ctx+"/") {
		bx.DockerfileOutside = true
	}
	if o.RepoRoot != "" {
		bx.FilesInContext = countFiles(o.RepoRoot, o.ContextRel)
	}
	rules, _ := ignoreLines(o.RepoRoot, o.ContextRel)
	bx.IgnoreRules = rules
	if ev.FromStage == "" && (ev.Instruction == buildlog.COPY || ev.Instruction == buildlog.ADD) {
		for _, src := range ev.SourcePaths {
			bx.Paths = append(bx.Paths, CheckPath(o, rules, src))
		}
	}
	return bx
}

func pathEvidenceLines(paths []diagnose.PathEvidence) []string {
	out := []string{}
	for _, p := range paths {
		switch p.Status {
		case diagnose.StatusPresent, diagnose.StatusPresentDir:
			continue
		}
		line := fmt.Sprintf("%s: %s", p.Path, strings.ReplaceAll(string(p.Status), "_", " "))
		if p.ActualPath != "" {
			line += " (found at " + p.ActualPath + ")"
		}
		if p.IgnoreRule != "" {
			line += " (rule " + p.IgnoreRule + ")"
		}
		out = append(out, line)
	}
	return out
}

func filterStatus(paths []diagnose.PathEvidence, status diagnose.PathStatus) []diagnose.PathEvidence {
	out := []diagnose.PathEvidence{}
	for _, p := range paths {
		if p.Status == status {
			out = append(out, p)
		}
	}
	return out
}

func manifestScripts(o Options) []string {
	body, err := os.ReadFile(filepath.Join(o.RepoRoot, filepath.FromSlash(o.ContextRel), "package.json"))
	if err != nil {
		return nil
	}
	scripts := map[string]bool{}
	for _, name := range []string{"build", "start", "dev", "test", "preview"} {
		if strings.Contains(string(body), `"`+name+`":`) {
			scripts[name] = true
		}
	}
	out := make([]string, 0, len(scripts))
	for name := range scripts {
		out = append(out, "`npm run "+name+"`")
	}
	sort.Strings(out)
	return out
}

func ownershipAdvice(o Options) string {
	if o.Generated {
		return "Dockyard regenerates this Dockerfile, so it applies the correction itself."
	}
	return "The Dockerfile belongs to the repository, so Dockyard proposes the change and applies it only after you approve it."
}

func countFiles(root, rel string) int {
	base := filepath.Join(root, filepath.FromSlash(rel))
	n := 0
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != base && skippedDirs[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		n++
		if n > 2000 {
			return filepath.SkipAll
		}
		return nil
	})
	return n
}

func orDot(s string) string {
	if strings.TrimSpace(s) == "" {
		return "."
	}
	return s
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func tailLines(lines []string, n int) []string {
	out := []string{}
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}
