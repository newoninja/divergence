package vt

import (
	"strings"
	"testing"
)

func render(t *testing.T, width, height int, input string) *Terminal {
	t.Helper()
	term := NewTerminal(width, height)
	if _, err := term.Write([]byte(input)); err != nil {
		t.Fatalf("write: %v", err)
	}
	return term
}

func TestPrintAndNewline(t *testing.T) {
	term := render(t, 20, 5, "hello\r\nworld")
	if got := term.Screen.Line(0); got != "hello" {
		t.Errorf("line 0 = %q, want %q", got, "hello")
	}
	if got := term.Screen.Line(1); got != "world" {
		t.Errorf("line 1 = %q, want %q", got, "world")
	}
}

func TestCarriageReturnOverwrites(t *testing.T) {
	// The shape of every progress bar ever written.
	term := render(t, 20, 3, "loading...\rdone!     ")
	if got := term.Screen.Line(0); got != "done!" {
		t.Errorf("line 0 = %q, want %q", got, "done!")
	}
}

func TestCursorMovement(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"absolute position", "\x1b[1;3Hxy", "  xy"},
		{"forward", "a\x1b[3Cb", "a   b"},
		{"back then overwrite", "abcdef\x1b[3Dxyz", "abcxyz"},
		{"column absolute", "abcdef\x1b[3Gz", "abzdef"},
		{"home", "abc\x1b[Hz", "zbc"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			term := render(t, 20, 5, tc.input)
			if got := term.Screen.Line(0); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErase(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"to end of line", "abcdef\x1b[3G\x1b[K", "ab"},
		{"to start of line", "abcdef\x1b[3G\x1b[1K", "   def"},
		{"whole line", "abcdef\x1b[2K", ""},
		{"delete characters", "abcdef\x1b[3G\x1b[2P", "abef"},
		{"insert blanks", "abcdef\x1b[3G\x1b[2@", "ab  cdef"},
		{"erase characters", "abcdef\x1b[3G\x1b[2X", "ab  ef"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			term := render(t, 20, 5, tc.input)
			if got := term.Screen.Line(0); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A character written in the last column must not move the cursor to the next
// line until the following character arrives. Getting this wrong inserts a
// blank line after every full-width line, which is a classic emulator bug and
// shows up downstream as diff noise on every wrapped line.
func TestDeferredWrap(t *testing.T) {
	term := render(t, 5, 4, "abcde")
	if got := term.Screen.Line(0); got != "abcde" {
		t.Errorf("line 0 = %q, want %q", got, "abcde")
	}
	if _, y := term.Screen.Cursor(); y != 0 {
		t.Errorf("cursor moved to row %d before the next character arrived", y)
	}

	term.Write([]byte("f"))
	if got := term.Screen.Line(1); got != "f" {
		t.Errorf("line 1 = %q, want %q", got, "f")
	}
}

func TestScrollbackCaptured(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 10; i++ {
		b.WriteString("line")
		b.WriteByte(byte('0' + i))
		b.WriteString("\r\n")
	}

	// Only three rows visible, so seven lines must land in scrollback. A tool
	// that only looked at the visible grid would compare the last few lines of
	// two build logs and call it a day.
	term := render(t, 20, 3, b.String())
	lines := term.Lines()

	if len(lines) < 10 {
		t.Fatalf("got %d lines, want at least 10: %q", len(lines), lines)
	}
	if lines[0] != "line0" {
		t.Errorf("first line = %q, want line0", lines[0])
	}
	if lines[9] != "line9" {
		t.Errorf("tenth line = %q, want line9", lines[9])
	}
}

func TestScrollRegion(t *testing.T) {
	// Restrict scrolling to rows 2-3, then fill past the bottom.
	term := render(t, 20, 5, "\x1b[2;3r\x1b[2;1Ha\r\nb\r\nc")
	if got := term.Screen.Line(1); got != "b" {
		t.Errorf("row 1 = %q, want b", got)
	}
	if got := term.Screen.Line(2); got != "c" {
		t.Errorf("row 2 = %q, want c", got)
	}
}

func TestUTF8(t *testing.T) {
	term := render(t, 20, 3, "héllo → 世界")
	if got := term.Screen.Line(0); got != "héllo → 世界" {
		t.Errorf("got %q", got)
	}
}

// Chunk boundaries land wherever the network or the recorder flushed. The
// rendered screen must not depend on where.
func TestChunkSplitIndependence(t *testing.T) {
	input := "\x1b[31mred\x1b[0m normal\r\n\x1b[1;5Hpositioned\x1b[K\r\ncafé → 世界\x1b[2A\x1b[10Gx"

	whole := render(t, 40, 6, input)
	want := whole.Render()

	for _, size := range []int{1, 2, 3, 5, 7, 11, 17} {
		term := NewTerminal(40, 6)
		for i := 0; i < len(input); i += size {
			end := i + size
			if end > len(input) {
				end = len(input)
			}
			term.Write([]byte(input[i:end]))
		}
		if got := term.Render(); got != want {
			t.Errorf("chunk size %d rendered differently:\ngot:  %q\nwant: %q", size, got, want)
		}
	}
}

// A recording of a killed program is full of truncated sequences. The parser
// has to recover rather than wedge, because everything after a wedged parser is
// garbage and the diff becomes useless from that point on.
func TestMalformedSequencesRecover(t *testing.T) {
	cases := []string{
		"\x1b[",           // CSI with nothing after it
		"\x1b[999999999m", // an absurd parameter
		"\x1b[;;;;m",      // empty parameters
		"\x1b]0;",         // unterminated OSC
		"\x1b",            // a bare escape
		"\x1b[38;5;",      // truncated extended colour
		"\xff\xfe",        // invalid UTF-8
		"\x1b[\x18[31m",   // CAN aborting a sequence
	}

	for _, prefix := range cases {
		term := render(t, 20, 3, prefix+"\x1b[2Jok")
		if !strings.Contains(term.Render(), "ok") {
			t.Errorf("parser did not recover after %q: %q", prefix, term.Render())
		}
	}
}

func TestParserStateAfterPartialSequence(t *testing.T) {
	p := New()
	screen := NewScreen(20, 3)
	p.Parse([]byte("\x1b[3"), screen)
	if p.State() != StateCSIParam {
		t.Errorf("state after partial CSI = %v, want StateCSIParam", p.State())
	}
	p.Parse([]byte("1m"), screen)
	if p.State() != StateGround {
		t.Errorf("state after complete CSI = %v, want StateGround", p.State())
	}
}

// The property the diff depends on: colour is an attribute, not content.
func TestColourIsNotContent(t *testing.T) {
	plain := render(t, 40, 3, "build failed")
	coloured := render(t, 40, 3, "\x1b[1;31mbuild\x1b[0m \x1b[31mfailed\x1b[0m")

	if plain.Render() != coloured.Render() {
		t.Errorf("colour changed the rendered text:\n%q\n%q", plain.Render(), coloured.Render())
	}
}

// Two ways of drawing the same progress bar must render identically. This is
// the single biggest source of false differences between two runs.
func TestProgressBarsConverge(t *testing.T) {
	withCR := render(t, 40, 3, "  0%\r 50%\r100%\r\ndone")
	withCursor := render(t, 40, 3, "  0%\x1b[1G 50%\x1b[1G100%\r\ndone")

	if withCR.Render() != withCursor.Render() {
		t.Errorf("redraw style changed the result:\n%q\n%q", withCR.Render(), withCursor.Render())
	}
	if !strings.Contains(withCR.Render(), "100%") {
		t.Errorf("final state lost: %q", withCR.Render())
	}
}

func TestSaveRestoreCursor(t *testing.T) {
	term := render(t, 20, 5, "abc\x1b7\r\nxyz\x1b8Z")
	if got := term.Screen.Line(0); got != "abcZ" {
		t.Errorf("line 0 = %q, want abcZ", got)
	}
}

func TestTabStops(t *testing.T) {
	term := render(t, 40, 3, "a\tb\tc")
	if got := term.Screen.Line(0); got != "a       b       c" {
		t.Errorf("got %q", got)
	}
}

func TestReset(t *testing.T) {
	term := render(t, 20, 3, "garbage\x1bcclean")
	if got := term.Screen.Line(0); got != "clean" {
		t.Errorf("got %q, want clean", got)
	}
}
