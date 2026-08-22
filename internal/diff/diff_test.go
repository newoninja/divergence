package diff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/newoninja/divergence/internal/cast"
)

// build assembles an asciicast recording from shell-integration-marked steps,
// which is what a modern shell emits and what the segmenter reads.
func build(steps ...[2]string) *cast.Cast {
	c := &cast.Cast{Header: cast.Header{Version: 2, Width: 80, Height: 24}}
	time := 0.0

	for _, step := range steps {
		command, output := step[0], step[1]
		time += 0.1
		// OSC 133: A prompt, B command start, C output start, D exit.
		c.Events = append(c.Events, cast.Event{
			Time: time, Kind: "o",
			Data: "\x1b]133;A\x07$ " + command + "\r\n\x1b]133;C\x07",
		})
		time += 0.1
		if output != "" {
			c.Events = append(c.Events, cast.Event{Time: time, Kind: "o", Data: output})
		}
		time += 0.1
		c.Events = append(c.Events, cast.Event{Time: time, Kind: "o", Data: "\x1b]133;D;0\x07"})
	}

	return c
}

func compare(t *testing.T, left, right *cast.Cast) Result {
	t.Helper()
	return Compare(cast.Replay(left), cast.Replay(right))
}

func TestIdenticalRunsProduceNoDiff(t *testing.T) {
	c := build(
		[2]string{"make build", "compiling...\r\ndone\r\n"},
		[2]string{"make test", "ok  25 tests\r\n"},
	)
	result := compare(t, c, c)

	if !result.Identical() {
		t.Fatalf("identical recordings reported as different at step %d", result.FirstDivergence)
	}
	if !result.Precise {
		t.Error("shell-integration markers were present but segmentation was reported as a guess")
	}
}

func TestFindsTheStepThatDiverged(t *testing.T) {
	left := build(
		[2]string{"make build", "compiling...\r\ndone\r\n"},
		[2]string{"make test", "ok  25 tests\r\n"},
		[2]string{"make lint", "clean\r\n"},
	)
	right := build(
		[2]string{"make build", "compiling...\r\ndone\r\n"},
		[2]string{"make test", "FAIL  TestRetry: timeout after 30s\r\n"},
		[2]string{"make lint", "clean\r\n"},
	)

	result := compare(t, left, right)

	if result.Identical() {
		t.Fatal("expected a difference")
	}
	diverged := result.Steps[result.FirstDivergence]
	if !strings.Contains(diverged.Command(), "make test") {
		t.Errorf("diverged at %q, want make test", diverged.Command())
	}

	// The steps before it must be reported as agreeing.
	for i := 0; i < result.FirstDivergence; i++ {
		if !result.Steps[i].Identical() {
			t.Errorf("step %d reported as differing but should match", i)
		}
	}
}

// The reason to render rather than diff bytes. These two runs display exactly
// the same thing and share almost no bytes.
func TestByteDifferentButVisuallyIdenticalRunsMatch(t *testing.T) {
	left := build([2]string{"make build", "  0%\r 50%\r100%\r\ndone\r\n"})
	right := build([2]string{"make build", "\x1b[32m  0%\x1b[0m\x1b[1G\x1b[32m 50%\x1b[0m\x1b[1G100%\r\ndone\r\n"})

	result := compare(t, left, right)
	if !result.Identical() {
		step := result.Steps[result.FirstDivergence]
		t.Errorf("progress-bar redraw style reported as a difference: %+v", step.Edits)
	}
}

// The reason to align commands rather than diff the whole log. One extra
// command near the top must not report everything after it as different.
func TestAnExtraStepDoesNotPoisonTheRest(t *testing.T) {
	left := build(
		[2]string{"make build", "done\r\n"},
		[2]string{"make test", "ok\r\n"},
	)
	right := build(
		[2]string{"make build", "done\r\n"},
		[2]string{"make generate", "generated 4 files\r\n"},
		[2]string{"make test", "ok\r\n"},
	)

	result := compare(t, left, right)

	var inserted, matched int
	for _, step := range result.Steps {
		switch step.Op {
		case OpInsert:
			inserted++
			if !strings.Contains(step.Command(), "make generate") {
				t.Errorf("wrong step reported as inserted: %q", step.Command())
			}
		case OpEqual:
			if step.Identical() {
				matched++
			}
		}
	}

	if inserted != 1 {
		t.Errorf("got %d inserted steps, want 1", inserted)
	}
	if matched != 2 {
		t.Errorf("got %d matching steps, want 2 — the extra command poisoned the alignment", matched)
	}
}

func TestExitCodeDifferenceIsADifference(t *testing.T) {
	c := &cast.Cast{Header: cast.Header{Version: 2, Width: 80, Height: 24}}
	c.Events = []cast.Event{
		{Time: 0.1, Kind: "o", Data: "\x1b]133;A\x07$ make test\r\n\x1b]133;C\x07"},
		{Time: 0.2, Kind: "o", Data: "same output\r\n"},
		{Time: 0.3, Kind: "o", Data: "\x1b]133;D;0\x07"},
	}

	failing := &cast.Cast{Header: c.Header}
	failing.Events = []cast.Event{
		{Time: 0.1, Kind: "o", Data: "\x1b]133;A\x07$ make test\r\n\x1b]133;C\x07"},
		{Time: 0.2, Kind: "o", Data: "same output\r\n"},
		{Time: 0.3, Kind: "o", Data: "\x1b]133;D;1\x07"},
	}

	result := compare(t, c, failing)
	if result.Identical() {
		t.Error("identical output but different exit codes should be a difference")
	}
}

func TestPromptFallbackWhenNoMarkers(t *testing.T) {
	plain := &cast.Cast{Header: cast.Header{Version: 2, Width: 80, Height: 24}}
	plain.Events = []cast.Event{
		{Time: 0.1, Kind: "o", Data: "$ make build\r\ndone\r\n$ make test\r\nok\r\n"},
	}

	session := cast.Replay(plain)
	if session.Precise {
		t.Error("no markers were present, so segmentation must be reported as a guess")
	}
	if len(session.Steps) < 2 {
		t.Errorf("got %d steps from prompt detection, want at least 2", len(session.Steps))
	}
}

func TestNormaliseCommandStripsThePrompt(t *testing.T) {
	cases := [][2]string{
		{"$ make test", "make test"},
		{"owen@laptop:~/proj$ make test", "make test"},
		{"root@ci-runner:/build# make test", "make test"},
		{"~/proj ❯ make test", "make test"},
		{"  make   test  ", "make test"},
	}

	for _, tc := range cases {
		if got := normaliseCommand(tc[0]); got != tc[1] {
			t.Errorf("normaliseCommand(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

// ── Myers ───────────────────────────────────────────────────────────────────

func TestMyersProducesAValidEditScript(t *testing.T) {
	cases := []struct{ a, b []string }{
		{nil, nil},
		{[]string{"a"}, nil},
		{nil, []string{"a"}},
		{[]string{"a", "b", "c"}, []string{"a", "b", "c"}},
		{[]string{"a", "b", "c"}, []string{"a", "x", "c"}},
		{[]string{"a", "b", "c"}, []string{"c", "b", "a"}},
		{[]string{"a", "b", "c", "d", "e"}, []string{"a", "c", "e"}},
		{[]string{"a", "c", "e"}, []string{"a", "b", "c", "d", "e"}},
		{strings.Fields("the quick brown fox"), strings.Fields("the slow brown dog")},
	}

	for i, tc := range cases {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			ops := Myers(tc.a, tc.b)

			// Replaying the script must reconstruct b from a exactly. That is
			// the only property that matters and it catches every off-by-one in
			// the backtrack.
			var got []string
			ai, bi := 0, 0
			for _, op := range ops {
				switch op {
				case OpEqual:
					if ai >= len(tc.a) || bi >= len(tc.b) {
						t.Fatalf("equal op ran past the end: a=%d b=%d", ai, bi)
					}
					if tc.a[ai] != tc.b[bi] {
						t.Fatalf("equal op over unequal items %q vs %q", tc.a[ai], tc.b[bi])
					}
					got = append(got, tc.a[ai])
					ai++
					bi++
				case OpDelete:
					ai++
				case OpInsert:
					got = append(got, tc.b[bi])
					bi++
				}
			}

			if ai != len(tc.a) || bi != len(tc.b) {
				t.Fatalf("script consumed a=%d/%d b=%d/%d", ai, len(tc.a), bi, len(tc.b))
			}
			if strings.Join(got, ",") != strings.Join(tc.b, ",") {
				t.Errorf("replay gave %v, want %v", got, tc.b)
			}
		})
	}
}

func TestMyersIsMinimal(t *testing.T) {
	// One changed element in the middle: exactly one delete and one insert.
	ops := Myers([]string{"a", "b", "c"}, []string{"a", "x", "c"})

	var edits int
	for _, op := range ops {
		if op != OpEqual {
			edits++
		}
	}
	if edits != 2 {
		t.Errorf("got %d edits for a one-element change, want 2: %v", edits, ops)
	}
}
