// Package cast reads asciicast v2 recordings and replays them into a terminal.
//
// asciicast v2 is used rather than a bespoke format because asciinema already
// records it, every terminal multiplexer and CI wrapper that exports terminal
// sessions targets it, and there are years of recordings sitting in it. A new
// format would mean nobody could diff anything they already had.
//
// The format is a JSON header line followed by newline-delimited
// `[time, "o", "data"]` events:
//
//	{"version": 2, "width": 80, "height": 24}
//	[0.1, "o", "$ make build\r\n"]
//	[0.3, "o", "compiling...\r\n"]
package cast

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/newoninja/divergence/internal/vt"
)

// Header is the first line of an asciicast v2 file.
type Header struct {
	Version   int               `json:"version"`
	Width     int               `json:"width"`
	Height    int               `json:"height"`
	Timestamp int64             `json:"timestamp,omitempty"`
	Command   string            `json:"command,omitempty"`
	Title     string            `json:"title,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
}

// Event is one recorded output (or input) event.
type Event struct {
	Time float64
	Kind string // "o" output, "i" input, "m" marker
	Data string
}

// Cast is a parsed recording.
type Cast struct {
	Header Header
	Events []Event
}

// Parse reads an asciicast v2 stream.
func Parse(r io.Reader) (*Cast, error) {
	scanner := bufio.NewScanner(r)
	// Recorded lines can be long — a full-screen redraw is one event.
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)

	if !scanner.Scan() {
		return nil, fmt.Errorf("empty recording")
	}

	var header Header
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil {
		return nil, fmt.Errorf("bad header: %w", err)
	}
	if header.Version != 2 {
		return nil, fmt.Errorf("unsupported asciicast version %d (only v2)", header.Version)
	}

	c := &Cast{Header: header}
	line := 1

	for scanner.Scan() {
		line++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}

		var tuple []json.RawMessage
		if err := json.Unmarshal([]byte(raw), &tuple); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if len(tuple) < 3 {
			return nil, fmt.Errorf("line %d: expected [time, kind, data]", line)
		}

		var event Event
		if err := json.Unmarshal(tuple[0], &event.Time); err != nil {
			return nil, fmt.Errorf("line %d: bad timestamp: %w", line, err)
		}
		if err := json.Unmarshal(tuple[1], &event.Kind); err != nil {
			return nil, fmt.Errorf("line %d: bad kind: %w", line, err)
		}
		if err := json.Unmarshal(tuple[2], &event.Data); err != nil {
			return nil, fmt.Errorf("line %d: bad data: %w", line, err)
		}

		c.Events = append(c.Events, event)
	}

	return c, scanner.Err()
}

// Write emits a recording in asciicast v2 form.
func (c *Cast) Write(w io.Writer) error {
	header, err := json.Marshal(c.Header)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s\n", header); err != nil {
		return err
	}
	for _, e := range c.Events {
		data, err := json.Marshal(e.Data)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "[%g, %q, %s]\n", e.Time, e.Kind, data); err != nil {
			return err
		}
	}
	return nil
}

// Duration is the timestamp of the last event.
func (c *Cast) Duration() float64 {
	if len(c.Events) == 0 {
		return 0
	}
	return c.Events[len(c.Events)-1].Time
}

// Step is one command and the output it produced.
//
// Segmenting a session into steps is what makes a useful diff possible. Without
// it, two runs that differ by one extra line at the top are reported as
// differing everywhere after it. With it, the report says which command behaved
// differently, which is the actual question.
type Step struct {
	// Command line, when it could be determined.
	Command string
	// Rendered output lines produced by this step.
	Lines []string
	// Exit status, when the shell reported one via OSC 133.
	ExitCode int
	HasExit  bool
	// Timestamp of the first event in this step.
	StartTime float64
}

// Session is a replayed recording, segmented into steps.
type Session struct {
	Header Header
	Steps  []Step
	// The full rendered output, whether or not segmentation worked.
	Lines []string
	// True when OSC 133 shell-integration markers were found. Segmentation
	// based on them is exact; the fallback is a heuristic.
	Precise bool
}

// osc133 captures the shell-integration marker sequences.
//
//	A  prompt start
//	B  command start (prompt end)
//	C  command output start
//	D;<code>  command finished
type marker struct {
	kind byte
	code int
	line int
}

type recorder struct {
	screen  *vt.Screen
	markers []marker
}

func (r *recorder) Print(ru rune)        { r.screen.Print(ru) }
func (r *recorder) Execute(b byte)       { r.screen.Execute(b) }
func (r *recorder) ESC(i []byte, f byte) { r.screen.ESC(i, f) }
func (r *recorder) CSI(p []int, i []byte, f byte) {
	r.screen.CSI(p, i, f)
}

func (r *recorder) OSC(params [][]byte) {
	r.screen.OSC(params)
	if len(params) < 2 || string(params[0]) != "133" {
		return
	}
	kind := params[1]
	if len(kind) == 0 {
		return
	}

	m := marker{kind: kind[0], line: len(r.screen.Lines())}
	if m.kind == 'D' && len(params) >= 3 {
		fmt.Sscanf(string(params[2]), "%d", &m.code)
	}
	r.markers = append(r.markers, m)
}

// Replay renders a recording and segments it into steps.
func Replay(c *Cast) *Session {
	width, height := c.Header.Width, c.Header.Height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}

	rec := &recorder{screen: vt.NewScreen(width, height)}
	parser := vt.New()

	for _, e := range c.Events {
		if e.Kind != "o" {
			continue
		}
		parser.Parse([]byte(e.Data), rec)
	}

	session := &Session{Header: c.Header, Lines: rec.screen.Lines()}

	if len(rec.markers) > 0 {
		session.Steps = stepsFromMarkers(session.Lines, rec.markers)
		session.Precise = true
	} else {
		session.Steps = stepsFromPrompts(session.Lines)
	}

	return session
}

func stepsFromMarkers(lines []string, markers []marker) []Step {
	var steps []Step
	var current *Step

	for _, m := range markers {
		switch m.kind {
		case 'C': // output begins
			if current != nil {
				steps = append(steps, *current)
			}
			command := ""
			if m.line > 0 && m.line <= len(lines) {
				command = strings.TrimSpace(lines[m.line-1])
			}
			current = &Step{Command: command}
		case 'D': // command finished
			if current != nil {
				current.ExitCode = m.code
				current.HasExit = true
			}
		}
	}
	if current != nil {
		steps = append(steps, *current)
	}

	// Attach output lines by walking the marker positions.
	assignLines(steps, lines, markers)
	return steps
}

func assignLines(steps []Step, lines []string, markers []marker) {
	starts := make([]int, 0, len(steps))
	for _, m := range markers {
		if m.kind == 'C' {
			starts = append(starts, m.line)
		}
	}
	for i := range steps {
		if i >= len(starts) {
			break
		}
		from := starts[i]
		to := len(lines)
		if i+1 < len(starts) {
			to = starts[i+1]
			// Do not swallow the next command's prompt line.
			if to > 0 {
				to--
			}
		}
		if from < 0 {
			from = 0
		}
		if to > len(lines) {
			to = len(lines)
		}
		if from < to {
			steps[i].Lines = append([]string(nil), lines[from:to]...)
		}
	}
}

// promptPattern matches the shapes shells actually print.
//
// Used only when the recording has no OSC 133 markers, which means an older
// shell or one without integration configured. It is a heuristic and reported
// as such: `Session.Precise` is false, so the diff can say the segmentation was
// guessed rather than presenting it as fact.
var promptPattern = regexp.MustCompile(`^(?:` +
	`[^$#>]*[$#]\s+\S` + // user@host:~$ command
	`|>\s+\S` + // > command
	`|[\w.-]+\s+[\w@:/~.-]*\s*[%›❯]\s+\S` + // zsh themes
	`)`)

func stepsFromPrompts(lines []string) []Step {
	var steps []Step
	var current *Step

	for _, line := range lines {
		if promptPattern.MatchString(line) {
			if current != nil {
				steps = append(steps, *current)
			}
			current = &Step{Command: strings.TrimSpace(line)}
			continue
		}
		if current == nil {
			current = &Step{Command: ""}
		}
		current.Lines = append(current.Lines, line)
	}

	if current != nil {
		steps = append(steps, *current)
	}
	return steps
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
