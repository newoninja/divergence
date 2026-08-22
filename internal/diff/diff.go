// Package diff compares two replayed terminal sessions.
//
// The comparison happens at two levels, and the two-level structure is the
// whole idea.
//
// Diffing rendered lines directly does work, and it produces an answer nobody
// can use. Two builds where the second ran one extra command near the top will
// report as differing from that point to the end, because a line-level diff has
// no notion that the two runs were doing different *things* — it only sees that
// the text stopped lining up.
//
// So: align the commands first, using an edit script over command lines. Then
// diff the output of each pair of matched commands independently. The report
// becomes "these two runs agreed until `make test`, and here is how its output
// differed", which is the question someone staring at a green local build and a
// red CI build is actually asking.
package diff

import (
	"strings"

	"github.com/newoninja/divergence/internal/cast"
)

// Op is an edit operation.
type Op int

const (
	OpEqual Op = iota
	OpInsert
	OpDelete
	OpChange
)

func (o Op) String() string {
	switch o {
	case OpEqual:
		return "="
	case OpInsert:
		return "+"
	case OpDelete:
		return "-"
	default:
		return "~"
	}
}

// LineEdit is one line-level difference.
type LineEdit struct {
	Op    Op
	Left  string
	Right string
	// Line numbers within the step, 1-based. Zero when absent on that side.
	LeftNum  int
	RightNum int
}

// StepDiff is the comparison of one aligned pair of steps.
type StepDiff struct {
	Op    Op
	Left  *cast.Step
	Right *cast.Step
	Edits []LineEdit
	// Index of the step in each session, 1-based.
	LeftIndex  int
	RightIndex int
}

// Identical reports whether this step produced the same output on both sides.
func (s StepDiff) Identical() bool {
	if s.Op != OpEqual && s.Op != OpChange {
		return false
	}
	for _, e := range s.Edits {
		if e.Op != OpEqual {
			return false
		}
	}
	return s.Left != nil && s.Right != nil && s.Left.ExitCode == s.Right.ExitCode
}

// Result is the full comparison.
type Result struct {
	Steps []StepDiff
	// Index into Steps of the first step that differs, or -1 when identical.
	FirstDivergence int
	// True when both sessions had exact shell-integration markers.
	Precise bool
}

// Identical reports whether the two sessions are equivalent.
func (r Result) Identical() bool { return r.FirstDivergence == -1 }

// Compare aligns and diffs two sessions.
func Compare(left, right *cast.Session) Result {
	leftKeys := make([]string, len(left.Steps))
	for i, s := range left.Steps {
		leftKeys[i] = normaliseCommand(s.Command)
	}
	rightKeys := make([]string, len(right.Steps))
	for i, s := range right.Steps {
		rightKeys[i] = normaliseCommand(s.Command)
	}

	script := Myers(leftKeys, rightKeys)

	result := Result{
		FirstDivergence: -1,
		Precise:         left.Precise && right.Precise,
	}

	li, ri := 0, 0
	for _, op := range script {
		switch op {
		case OpEqual:
			l, r := &left.Steps[li], &right.Steps[ri]
			sd := StepDiff{
				Op:         OpEqual,
				Left:       l,
				Right:      r,
				LeftIndex:  li + 1,
				RightIndex: ri + 1,
				Edits:      diffLines(l.Lines, r.Lines),
			}
			result.Steps = append(result.Steps, sd)
			li++
			ri++
		case OpDelete:
			result.Steps = append(result.Steps, StepDiff{
				Op: OpDelete, Left: &left.Steps[li], LeftIndex: li + 1,
			})
			li++
		case OpInsert:
			result.Steps = append(result.Steps, StepDiff{
				Op: OpInsert, Right: &right.Steps[ri], RightIndex: ri + 1,
			})
			ri++
		}
	}

	for i, s := range result.Steps {
		if !s.Identical() {
			result.FirstDivergence = i
			break
		}
	}

	return result
}

// normaliseCommand strips what differs between machines but not between runs.
//
// A command recorded on a laptop and in CI differs in its prompt, its working
// directory and its user, and none of that is the command. Aligning on the raw
// line would fail to match anything and the diff would report two completely
// unrelated sessions.
func normaliseCommand(command string) string {
	s := strings.TrimSpace(command)

	// Drop everything up to and including the last prompt character, which is
	// where the shell stops and the command starts.
	for _, marker := range []string{"$ ", "# ", "❯ ", "› ", "% ", "> "} {
		if idx := strings.LastIndex(s, marker); idx >= 0 {
			s = s[idx+len(marker):]
			break
		}
	}

	return strings.Join(strings.Fields(s), " ")
}

// diffLines produces a line-level edit script for one step's output.
func diffLines(left, right []string) []LineEdit {
	l := normaliseLines(left)
	r := normaliseLines(right)
	script := Myers(l, r)

	var edits []LineEdit
	li, ri := 0, 0

	for _, op := range script {
		switch op {
		case OpEqual:
			edits = append(edits, LineEdit{
				Op: OpEqual, Left: left[li], Right: right[ri],
				LeftNum: li + 1, RightNum: ri + 1,
			})
			li++
			ri++
		case OpDelete:
			edits = append(edits, LineEdit{Op: OpDelete, Left: left[li], LeftNum: li + 1})
			li++
		case OpInsert:
			edits = append(edits, LineEdit{Op: OpInsert, Right: right[ri], RightNum: ri + 1})
			ri++
		}
	}

	return edits
}

func normaliseLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimRight(l, " \t")
	}
	return out
}

// Myers computes a shortest edit script between two sequences.
//
// The greedy algorithm from "An O(ND) Difference Algorithm and Its Variations",
// with the standard trace-and-backtrack so the result is an actual edit script
// rather than just a distance. Running time is O((N+M)D) where D is the size of
// the difference — which is the right complexity for this job, because two runs
// of the same build are usually almost identical and D is tiny.
func Myers[T comparable](a, b []T) []Op {
	n, m := len(a), len(b)

	if n == 0 {
		ops := make([]Op, m)
		for i := range ops {
			ops[i] = OpInsert
		}
		return ops
	}
	if m == 0 {
		ops := make([]Op, n)
		for i := range ops {
			ops[i] = OpDelete
		}
		return ops
	}

	max := n + m
	offset := max
	v := make([]int, 2*max+1)
	trace := make([][]int, 0, max+1)

	for d := 0; d <= max; d++ {
		snapshot := make([]int, len(v))
		copy(snapshot, v)
		trace = append(trace, snapshot)

		for k := -d; k <= d; k += 2 {
			var x int
			// Choose whether we arrived here by moving down (insert) or right
			// (delete); prefer the one that has advanced further.
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k

			// Follow the diagonal as far as the sequences agree.
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			v[offset+k] = x

			if x >= n && y >= m {
				return backtrack(trace, a, b, offset)
			}
		}
	}

	return nil
}

func backtrack[T comparable](trace [][]int, a, b []T, offset int) []Op {
	n, m := len(a), len(b)
	x, y := n, m
	var reversed []Op

	for d := len(trace) - 1; d > 0; d-- {
		v := trace[d]
		k := x - y

		var prevK int
		if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}

		prevX := v[offset+prevK]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			reversed = append(reversed, OpEqual)
			x--
			y--
		}

		if y > prevY {
			reversed = append(reversed, OpInsert)
		} else if x > prevX {
			reversed = append(reversed, OpDelete)
		}

		x, y = prevX, prevY
	}

	// Any remaining diagonal at the start.
	for x > 0 && y > 0 {
		reversed = append(reversed, OpEqual)
		x--
		y--
	}

	ops := make([]Op, len(reversed))
	for i, op := range reversed {
		ops[len(reversed)-1-i] = op
	}
	return ops
}

// Command returns a label for this step, from whichever side has one.
func (s StepDiff) Command() string {
	if s.Left != nil && s.Left.Command != "" {
		return s.Left.Command
	}
	if s.Right != nil && s.Right.Command != "" {
		return s.Right.Command
	}
	return "(no command)"
}
