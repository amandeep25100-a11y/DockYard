// Package buildlog parses real Docker BuildKit output into structured evidence.
//
// A build log is untrusted data. This package only reads it: it never executes
// a command, a path or an instruction found in it. What it extracts is what the
// rest of DIR reasons about, so every field is derived from a pattern that the
// parser recognises and the raw excerpt is kept next to it.
//
// BuildKit's plain progress output is a stream of steps:
//
//	#6 [3/7] COPY frontend/package.json ./package.json
//	#6 ERROR: failed to calculate checksum of ref ...: "/frontend/package.json": not found
//
// and a summary that repeats the failing instruction with a line number:
//
//	Dockerfile.dockyard:6
//	   4 |     COPY frontend/package-lock.json ./package-lock.json
//	   6 | >>> COPY frontend/ ./
//	ERROR: failed to solve: failed to compute cache key: ... "/frontend": not found
package buildlog

import (
	"regexp"
	"strconv"
	"strings"
)

// Instruction is a Dockerfile instruction that can fail.
type Instruction string

const (
	COPY       Instruction = "COPY"
	ADD        Instruction = "ADD"
	RUN        Instruction = "RUN"
	WORKDIR    Instruction = "WORKDIR"
	FROM       Instruction = "FROM"
	ARG        Instruction = "ARG"
	ENV        Instruction = "ENV"
	EXPOSE     Instruction = "EXPOSE"
	ENTRYPOINT Instruction = "ENTRYPOINT"
	CMD        Instruction = "CMD"
	UNKNOWN    Instruction = "UNKNOWN"
)

// ErrorKind is the class of the message BuildKit printed.
type ErrorKind string

const (
	// KindSourceMissing means a COPY/ADD source could not be resolved in the
	// build context. This is a symptom, not a root cause: the file may exist in
	// the repository but outside the context, or be excluded by .dockerignore.
	KindSourceMissing ErrorKind = "source_missing"
	// KindDockerfileUnreadable means the Dockerfile itself could not be loaded.
	KindDockerfileUnreadable ErrorKind = "dockerfile_unreadable"
	// KindDockerfileParse means the Dockerfile syntax was rejected.
	KindDockerfileParse ErrorKind = "dockerfile_parse"
	// KindRunFailed means a RUN step returned a non-zero status.
	KindRunFailed ErrorKind = "run_failed"
	// KindNetwork means a registry or network operation failed.
	KindNetwork ErrorKind = "network"
	// KindTimeout means a step exceeded its budget.
	KindTimeout ErrorKind = "timeout"
	// KindDisk means the build host ran out of space.
	KindDisk ErrorKind = "disk"
	// KindBaseImage means the base image could not be resolved.
	KindBaseImage ErrorKind = "base_image"
	// KindUnknown is used when the output has no recognised shape.
	KindUnknown ErrorKind = "unknown"
)

// Step is one BuildKit step with its instruction and error, if any.
type Step struct {
	ID          string      `json:"id"`
	Stage       string      `json:"stage,omitempty"`
	Instruction Instruction `json:"instruction"`
	Text        string      `json:"text"`
	Error       string      `json:"error,omitempty"`
	// Output is what the step printed inside the image (a failed RUN usually
	// explains itself here, not in the ERROR line).
	Output  []string `json:"output,omitempty"`
	Excerpt string   `json:"excerpt,omitempty"`
	// Order is the line index in which the step was first seen.
	Order int `json:"order"`
}

// Evidence is the structured reading of one failed build.
type Evidence struct {
	// Symptom is the failure code Dockyard already knows for this shape.
	Symptom string `json:"symptom"`
	// DockerfilePath is the Dockerfile named in the output, or "".
	DockerfilePath string `json:"dockerfile_path,omitempty"`
	// DockerfileLine is the 1-based line number of the failing instruction.
	DockerfileLine int `json:"dockerfile_line,omitempty"`
	// BuildStage is the stage alias ("" for an unnamed stage).
	BuildStage string `json:"build_stage,omitempty"`
	// Step is the BuildKit step id, e.g. "#6".
	Step string `json:"step,omitempty"`
	// Instruction is the failing instruction.
	Instruction Instruction `json:"instruction,omitempty"`
	// InstructionText is the instruction as printed, without the step prefix.
	InstructionText string `json:"instruction_text,omitempty"`
	// SourcePaths are the COPY/ADD sources, context-relative after cleaning,
	// or repository-relative paths when Docker printed an absolute one.
	SourcePaths []string `json:"source_paths,omitempty"`
	// DestinationPath is the last argument of a COPY/ADD.
	DestinationPath string `json:"destination_path,omitempty"`
	// FromStage is the stage named by --from, when the copy is stage-to-stage.
	FromStage string `json:"from_stage,omitempty"`
	// ExitCode is the exit status of a failed RUN, when printed.
	ExitCode int `json:"exit_code,omitempty"`
	// ErrorKind classifies the message shape.
	ErrorKind ErrorKind `json:"error_kind"`
	// ErrorExcerpt is the raw failing output, trimmed.
	ErrorExcerpt string `json:"error_excerpt,omitempty"`
	// Transient is true only for a condition that may pass on retry.
	Transient bool `json:"transient"`
	// Steps holds every step that reported an error.
	Steps []Step `json:"steps,omitempty"`
}

var (
	stepHeadRe    = regexp.MustCompile(`^#(\d+)\s+(.*)$`)
	stageHeadRe   = regexp.MustCompile(`^\[([^\]]*)\]\s*(.*)$`)
	stagesRe      = regexp.MustCompile(`^\[?([A-Za-z0-9_.-]+)?\s*(\d+)/(\d+)\]\s*(.*)$`)
	errorLineRe   = regexp.MustCompile(`^#(\d+)\s+ERROR:\s*(.*)$`)
	quotedPathRe  = regexp.MustCompile(`"([^"]+)":\s*not found`)
	statPathRe    = regexp.MustCompile(`stat\s+([^:\s]+):\s*no such file or directory`)
	notInCtxRe    = regexp.MustCompile(`(?i)([^\s"]+):\s*not found in build context`)
	solveErrRe    = regexp.MustCompile(`(?i)^ERROR:\s*(?:failed to build:\s*)?failed to solve:\s*(.*)$`)
	fileLineRe    = regexp.MustCompile(`^([A-Za-z0-9_.\-/]+):(\d+)$`)
	parseErrRe    = regexp.MustCompile(`(?i)dockerfile parse error.*?line\s+(\d+)|^([A-Za-z0-9_.\-/]+):(\d+):\s*(.*)$`)
	readErrRe     = regexp.MustCompile(`(?i)failed to read dockerfile:\s*(.*)$`)
	exitCodeRe    = regexp.MustCompile(`(?i)exit code:\s*(\d+)`)
	fenceRe       = regexp.MustCompile(`^>>>\s*(.*)$`)
	instructionRe = regexp.MustCompile(`^([A-Za-z]+)\b\s*(.*)$`)

	transientMarkers = []string{
		"tls handshake timeout", "i/o timeout", "connection reset by peer", "econnreset",
		"etimedout", "temporary failure in name resolution", "eai_again", "502 bad gateway",
		"503 service unavailable", "429 too many requests", "toomanyrequests",
		"unexpected eof", "network is unreachable", "connection refused",
	}
	diskMarkers    = []string{"no space left on device", "cannot allocate disk space", "disk quota exceeded"}
	networkMarkers = []string{"failed to resolve source metadata", "failed to do request", "pull access denied", "no such host"}
)

// Parse reads BuildKit output lines and returns structured evidence. It never
// fails: output it does not understand produces KindUnknown with the tail as
// the excerpt.
func Parse(lines []string) Evidence {
	ev := Evidence{ErrorKind: KindUnknown, Steps: []Step{}}
	steps := map[string]*Step{}
	order := []string{}
	current := ""
	var globalErrors []string
	var lastFence string

	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if m := errorLineRe.FindStringSubmatch(trimmed); len(m) == 3 {
			id := "#" + m[1]
			st, ok := steps[id]
			if !ok {
				st = &Step{ID: id, Instruction: UNKNOWN, Order: i}
				steps[id] = st
				order = append(order, id)
			}
			if st.Error == "" {
				st.Error = strings.TrimSpace(m[2])
			}
			continue
		}
		if m := stepHeadRe.FindStringSubmatch(trimmed); len(m) == 3 {
			id := "#" + m[1]
			body := strings.TrimSpace(m[2])
			if strings.HasPrefix(body, "ERROR") {
				continue
			}
			if st, ok := steps[id]; ok {
				if st.Text == "" {
					st.Text = body
				}
			} else {
				steps[id] = &Step{ID: id, Text: body, Order: i}
				order = append(order, id)
			}
			current = id
			st := steps[id]
			// A step header with a stage and an instruction.
			if sm := stagesRe.FindStringSubmatch(body); len(sm) == 5 {
				st.Stage = sm[1]
				if strings.EqualFold(st.Stage, "internal") {
					st.Text = ""
					continue
				}
				text := strings.TrimSpace(sm[4])
				if !isControlLine(text) {
					st.Text = text
					st.Instruction, st.Excerpt = classifyInstruction(text)
				}
				continue
			}
			// Anything else after the step id is the step's own output, including
			// a multi-line error that BuildKit prefixes with the step id.
			if !isControlLine(body) {
				if len(st.Output) < 200 {
					st.Output = append(st.Output, body)
				}
			}
			continue
		}
		if m := solveErrRe.FindStringSubmatch(trimmed); len(m) == 2 {
			globalErrors = append(globalErrors, strings.TrimSpace(m[1]))
			continue
		}
		if m := fenceRe.FindStringSubmatch(trimmed); len(m) == 2 {
			lastFence = strings.TrimSpace(m[1])
			continue
		}
		if m := fileLineRe.FindStringSubmatch(trimmed); len(m) == 3 {
			// The summary names the Dockerfile and the failing line.
			if n, err := strconv.Atoi(m[2]); err == nil && !strings.HasPrefix(trimmed, "#") {
				ev.DockerfilePath, ev.DockerfileLine = m[1], n
			}
			continue
		}
		if current != "" {
			st := steps[current]
			if st.Instruction == UNKNOWN && st.Text == "" {
				st.Text = trimmed
			}
			if st.Excerpt == "" {
				st.Excerpt = trimmed
			}
			if len(st.Output) < 200 {
				st.Output = append(st.Output, trimmed)
			}
		}
	}

	// Prefer the step the final error names; otherwise the first erroring
	// COPY/ADD, then the first erroring step, then the last one.
	var failing []*Step
	for _, id := range order {
		if steps[id].Error != "" {
			failing = append(failing, steps[id])
		}
	}
	chosen := pickFailing(failing)
	if chosen != nil {
		ev.Step = chosen.ID
		ev.BuildStage = chosen.Stage
		ev.Instruction = chosen.Instruction
		ev.InstructionText = chosen.Text
		ev.ErrorExcerpt = excerptOf(chosen)
		if chosen.Instruction == COPY || chosen.Instruction == ADD {
			_, ev.DestinationPath, ev.FromStage = splitCopyArgs(chosen.Text)
			// Every failing copy step names a path Docker could not see. They are
			// all evidence, even though one of them is reported as the failure.
			for _, st := range failing {
				if st.Instruction == COPY || st.Instruction == ADD {
					src, _, from := splitCopyArgs(st.Text)
					if from != "" {
						ev.FromStage = from
						continue
					}
					ev.SourcePaths = append(ev.SourcePaths, src...)
				}
			}
		}
		if ev.ErrorExcerpt == "" && chosen.Excerpt != "" {
			ev.ErrorExcerpt = trimExcerpt(chosen.Excerpt)
		}
	}
	if ev.ErrorExcerpt == "" && len(globalErrors) > 0 {
		ev.ErrorExcerpt = trimExcerpt(globalErrors[len(globalErrors)-1])
	}
	if ev.InstructionText == "" && lastFence != "" {
		ev.Instruction, _ = classifyInstruction(lastFence)
		ev.InstructionText = lastFence
		if ev.Instruction == COPY || ev.Instruction == ADD {
			ev.SourcePaths, ev.DestinationPath, ev.FromStage = splitCopyArgs(lastFence)
		}
	}
	for _, st := range failing {
		ev.Steps = append(ev.Steps, *st)
	}

	// A path named in a "not found" message is the strongest available
	// evidence of which source failed, even when the instruction did not parse.
	combined := ev.ErrorExcerpt + "\n" + strings.Join(globalErrors, "\n")
	if len(ev.SourcePaths) == 0 {
		if p := firstPath(combined); p != "" {
			ev.SourcePaths = []string{p}
		}
	}
	if n := exitCode(combined); n > 0 {
		ev.ExitCode = n
	}
	ev.ErrorKind = kindOf(combined, ev.Instruction)
	ev.Symptom = symptomOf(ev.ErrorKind)
	ev.Transient = isTransient(combined)
	if ev.DockerfilePath == "" {
		if m := readErrRe.FindStringSubmatch(combined); len(m) == 2 {
			ev.DockerfilePath = strings.TrimSpace(m[1])
			ev.ErrorKind = KindDockerfileUnreadable
			ev.Symptom = symptomOf(KindDockerfileUnreadable)
		}
	}
	if ev.DockerfileLine == 0 {
		if m := parseErrRe.FindStringSubmatch(combined); len(m) > 0 {
			for _, g := range m[1:] {
				if n, err := strconv.Atoi(g); err == nil && n > 0 {
					ev.DockerfileLine = n
					break
				}
			}
		}
	}
	ev.SourcePaths = cleanPaths(ev.SourcePaths)
	return ev
}

// pickFailing chooses the most informative failing step. BuildKit reports every
// step whose inputs it could not load, and marks unrelated steps CACHED, so the
// last error is not always the interesting one.
// isControlLine reports whether a BuildKit line is progress metadata rather than
// an instruction or program output.
func isControlLine(text string) bool {
	if text == "" || strings.HasPrefix(text, "[") {
		return false
	}
	for _, prefix := range []string{"CACHED", "DONE", "ERROR", "CANCLED", "CANCELED", "transferred", "transferring", "resolve ", "sha256:"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

// excerptOf builds the raw evidence for a step. A failed COPY is explained by
// the ERROR line; a failed RUN is explained by what the program printed.
func excerptOf(st *Step) string {
	parts := []string{}
	if st.Instruction == RUN {
		// The useful line is usually the last thing the program printed, so the
		// tail is kept rather than the first lines of build output.
		out := st.Output
		if len(out) > 12 {
			out = out[len(out)-12:]
		}
		parts = append(parts, out...)
		if st.Error != "" {
			parts = append(parts, st.Error)
		}
	} else {
		if st.Error != "" {
			parts = append(parts, st.Error)
		}
		parts = append(parts, st.Output...)
	}
	return trimExcerpt(strings.Join(parts, "\n"))
}

func pickFailing(steps []*Step) *Step {
	if len(steps) == 0 {
		return nil
	}
	for _, st := range steps {
		if (st.Instruction == COPY || st.Instruction == ADD) && st.Error != "" {
			return st
		}
	}
	for _, st := range steps {
		if st.Instruction == RUN {
			return st
		}
	}
	return steps[len(steps)-1]
}

func classifyInstruction(text string) (Instruction, string) {
	trimmed := strings.TrimSpace(text)
	// "COPY --from=builder /a /b" and "RUN |1 foo=bar /bin/sh -c ..."
	if strings.HasPrefix(trimmed, "|") {
		if i := strings.Index(trimmed, " "); i > 0 {
			trimmed = strings.TrimSpace(trimmed[i:])
		}
	}
	m := instructionRe.FindStringSubmatch(trimmed)
	if len(m) != 3 {
		return UNKNOWN, trimmed
	}
	switch strings.ToUpper(m[1]) {
	case "COPY":
		return COPY, trimmed
	case "ADD":
		return ADD, trimmed
	case "RUN":
		return RUN, trimmed
	case "WORKDIR":
		return WORKDIR, trimmed
	case "FROM":
		return FROM, trimmed
	case "ARG":
		return ARG, trimmed
	case "ENV":
		return ENV, trimmed
	case "EXPOSE":
		return EXPOSE, trimmed
	case "ENTRYPOINT":
		return ENTRYPOINT, trimmed
	case "CMD":
		return CMD, trimmed
	}
	return UNKNOWN, trimmed
}

// splitCopyArgs separates the sources, the destination and the stage flag of a
// COPY/ADD instruction. Quotes are honoured, so a path with spaces stays one
// argument.
func splitCopyArgs(text string) (sources []string, dest string, from string) {
	fields := tokenize(text)
	if len(fields) < 2 {
		return nil, "", ""
	}
	fields = fields[1:] // drop the instruction
	args := []string{}
	for _, f := range fields {
		switch {
		case strings.HasPrefix(f, "--from="):
			from = strings.TrimPrefix(f, "--from=")
		case strings.HasPrefix(f, "--"):
			// --chown, --chmod, --link: not a path.
		default:
			args = append(args, f)
		}
	}
	if len(args) < 2 {
		if len(args) == 1 {
			return nil, args[0], from
		}
		return nil, "", from
	}
	dest = args[len(args)-1]
	return args[:len(args)-1], dest, from
}

// tokenize splits an instruction into shell-like words, honouring single and
// double quotes and backslash escapes.
func tokenize(s string) []string {
	out := []string{}
	var cur strings.Builder
	quote := rune(0)
	escaped := false
	flushed := false
	flush := func() {
		if cur.Len() > 0 || flushed {
			out = append(out, cur.String())
			cur.Reset()
			flushed = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			flushed = true
		case r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			flushed = true
		case r == '\'' || r == '"':
			quote = r
			flushed = true
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
			flushed = true
		}
	}
	flush()
	return out
}

func firstPath(text string) string {
	for _, re := range []*regexp.Regexp{quotedPathRe, statPathRe, notInCtxRe} {
		if m := re.FindStringSubmatch(text); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func cleanPaths(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.TrimSpace(p)
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func exitCode(text string) int {
	if m := exitCodeRe.FindStringSubmatch(text); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}

func kindOf(text string, instr Instruction) ErrorKind {
	lower := strings.ToLower(text)
	switch {
	case containsAny(lower, diskMarkers):
		return KindDisk
	case strings.Contains(lower, "context canceled") || strings.Contains(lower, "deadline exceeded"),
		strings.Contains(lower, "timeout"):
		return KindTimeout
	case strings.Contains(lower, "failed to read dockerfile"):
		return KindDockerfileUnreadable
	case strings.Contains(lower, "dockerfile parse error"), strings.Contains(lower, "unknown instruction"):
		return KindDockerfileParse
	case containsAny(lower, transientMarkers):
		return KindNetwork
	case containsAny(lower, networkMarkers):
		return KindBaseImage
	case strings.Contains(lower, "not found in build context"),
		strings.Contains(lower, "failed to compute cache key"),
		strings.Contains(lower, "failed to calculate checksum"),
		strings.Contains(lower, "no such file or directory") && (instr == COPY || instr == ADD):
		return KindSourceMissing
	case instr == COPY || instr == ADD:
		return KindSourceMissing
	case strings.Contains(lower, "exit code:"), instr == RUN:
		return KindRunFailed
	}
	return KindUnknown
}

// FullText joins the output of every step, for classification that must not
// depend on a truncated excerpt. It is bounded so a hostile log cannot exhaust
// memory.
func (e Evidence) FullText() string {
	var b strings.Builder
	b.WriteString(e.ErrorExcerpt)
	for _, st := range e.Steps {
		if b.Len() > 64*1024 {
			break
		}
		b.WriteString("\n")
		b.WriteString(st.Text)
		b.WriteString("\n")
		b.WriteString(st.Error)
		for _, line := range st.Output {
			b.WriteString("\n")
			b.WriteString(line)
		}
	}
	return b.String()
}

func symptomOf(kind ErrorKind) string {
	switch kind {
	case KindSourceMissing:
		return "missing_source_file"
	case KindDockerfileUnreadable, KindDockerfileParse:
		return "dockerfile_invalid"
	case KindNetwork:
		return "network_transient"
	case KindBaseImage:
		return "image_unavailable"
	case KindTimeout:
		return "build_timeout"
	case KindDisk:
		return "disk_exhausted"
	}
	return ""
}

func isTransient(text string) bool {
	lower := strings.ToLower(text)
	if containsAny(lower, diskMarkers) {
		return false
	}
	return containsAny(lower, transientMarkers)
}

func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func trimExcerpt(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 900 {
		return s[len(s)-900:]
	}
	return s
}
