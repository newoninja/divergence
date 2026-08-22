package vt

import "strings"

// Cell is one character position on the screen.
type Cell struct {
	Rune rune
	// Attributes are kept separate from the rune so a diff can ignore them.
	// Colour changes constantly between runs — a TTY versus a CI pipe, a
	// different TERM, a tool that decided to disable colour — and reporting
	// those as differences would bury the one line that actually changed.
	Fg, Bg                   int
	Bold, Underline, Reverse bool
}

// Blank is an empty cell.
var Blank = Cell{Rune: ' ', Fg: -1, Bg: -1}

// Screen is a terminal screen with scrollback.
//
// The whole point of this type: it is the thing a diff should operate on.
// Bytes are instructions; this is the result.
type Screen struct {
	Width, Height int

	grid   [][]Cell
	cursor struct{ X, Y int }
	saved  struct{ X, Y int }

	current Cell
	// Scrollback holds lines pushed off the top. A build log is mostly
	// scrollback, so a diff that only looked at the visible grid would compare
	// the last twenty-four lines of two runs and call it a day.
	scrollback []string
	maxScroll  int

	// Margins for scrolling regions (DECSTBM), zero-indexed and inclusive.
	scrollTop, scrollBottom int

	autowrap    bool
	pendingWrap bool
}

// NewScreen returns a blank screen.
func NewScreen(width, height int) *Screen {
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	s := &Screen{
		Width:        width,
		Height:       height,
		current:      Blank,
		maxScroll:    100000,
		scrollTop:    0,
		scrollBottom: height - 1,
		autowrap:     true,
	}
	s.grid = make([][]Cell, height)
	for y := range s.grid {
		s.grid[y] = blankLine(width)
	}
	return s
}

func blankLine(width int) []Cell {
	line := make([]Cell, width)
	for i := range line {
		line[i] = Blank
	}
	return line
}

// Cursor returns the current cursor position.
func (s *Screen) Cursor() (int, int) { return s.cursor.X, s.cursor.Y }

// Line returns the visible line at y as a string, with trailing blanks removed.
func (s *Screen) Line(y int) string {
	if y < 0 || y >= s.Height {
		return ""
	}
	var b strings.Builder
	for _, c := range s.grid[y] {
		b.WriteRune(c.Rune)
	}
	return strings.TrimRight(b.String(), " ")
}

// Lines returns every line that has been on screen: scrollback then visible,
// with trailing blank lines trimmed.
//
// This is what a diff consumes.
func (s *Screen) Lines() []string {
	out := make([]string, 0, len(s.scrollback)+s.Height)
	out = append(out, s.scrollback...)
	for y := 0; y < s.Height; y++ {
		out = append(out, s.Line(y))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// String renders everything as text.
func (s *Screen) String() string { return strings.Join(s.Lines(), "\n") }

// ── Handler implementation ──────────────────────────────────────────────────

// Print writes a rune at the cursor.
func (s *Screen) Print(r rune) {
	if s.pendingWrap && s.autowrap {
		s.cursor.X = 0
		s.lineFeed()
		s.pendingWrap = false
	}
	if s.cursor.X >= s.Width {
		if !s.autowrap {
			s.cursor.X = s.Width - 1
		} else {
			s.cursor.X = 0
			s.lineFeed()
		}
	}

	cell := s.current
	cell.Rune = r
	s.grid[s.cursor.Y][s.cursor.X] = cell

	s.cursor.X++
	// Deferred wrap: a character written in the last column does not move the
	// cursor to the next line until the *following* character arrives. Getting
	// this wrong inserts a blank line after every full-width line, which is a
	// classic emulator bug and shows up as spurious diff noise.
	if s.cursor.X >= s.Width {
		s.cursor.X = s.Width - 1
		s.pendingWrap = true
	}
}

// Execute handles a control character.
func (s *Screen) Execute(b byte) {
	switch b {
	case '\n', 0x0b, 0x0c: // LF, VT, FF
		s.lineFeed()
		s.pendingWrap = false
	case '\r':
		s.cursor.X = 0
		s.pendingWrap = false
	case '\b':
		if s.cursor.X > 0 {
			s.cursor.X--
		}
		s.pendingWrap = false
	case '\t':
		next := ((s.cursor.X / 8) + 1) * 8
		if next >= s.Width {
			next = s.Width - 1
		}
		s.cursor.X = next
		s.pendingWrap = false
	}
}

// ESC handles a non-CSI escape sequence.
func (s *Screen) ESC(intermediates []byte, final byte) {
	if len(intermediates) > 0 {
		// Charset selection and similar. Ignored: they do not change content
		// for the purposes of a diff.
		return
	}
	switch final {
	case '7':
		s.saved = s.cursor
	case '8':
		s.cursor = s.saved
	case 'D': // IND
		s.lineFeed()
	case 'M': // RI, reverse index
		s.reverseIndex()
	case 'E': // NEL
		s.cursor.X = 0
		s.lineFeed()
	case 'c': // RIS, full reset
		s.reset()
	}
}

// OSC handles an operating-system command. Title changes and hyperlinks carry
// no screen content, so they are dropped.
func (s *Screen) OSC(params [][]byte) {}

// CSI handles a control sequence.
func (s *Screen) CSI(params []int, intermediates []byte, final byte) {
	arg := func(i, def int) int {
		if i < len(params) && params[i] != 0 {
			return params[i]
		}
		if i < len(params) && params[i] == 0 && def == 0 {
			return 0
		}
		return def
	}

	private := len(intermediates) > 0 && intermediates[0] == '?'

	switch final {
	case 'A': // CUU
		s.moveCursor(0, -arg(0, 1))
	case 'B': // CUD
		s.moveCursor(0, arg(0, 1))
	case 'C': // CUF
		s.moveCursor(arg(0, 1), 0)
	case 'D': // CUB
		s.moveCursor(-arg(0, 1), 0)
	case 'E': // CNL
		s.cursor.X = 0
		s.moveCursor(0, arg(0, 1))
	case 'F': // CPL
		s.cursor.X = 0
		s.moveCursor(0, -arg(0, 1))
	case 'G', '`': // CHA
		s.setCursor(arg(0, 1)-1, s.cursor.Y)
	case 'd': // VPA
		s.setCursor(s.cursor.X, arg(0, 1)-1)
	case 'H', 'f': // CUP
		s.setCursor(arg(1, 1)-1, arg(0, 1)-1)
	case 'J':
		s.eraseDisplay(argRaw(params, 0))
	case 'K':
		s.eraseLine(argRaw(params, 0))
	case 'L': // IL, insert lines
		s.insertLines(arg(0, 1))
	case 'M': // DL, delete lines
		s.deleteLines(arg(0, 1))
	case 'P': // DCH, delete characters
		s.deleteChars(arg(0, 1))
	case '@': // ICH, insert blanks
		s.insertChars(arg(0, 1))
	case 'X': // ECH, erase characters
		s.eraseChars(arg(0, 1))
	case 'S': // SU, scroll up
		for i := 0; i < arg(0, 1); i++ {
			s.scrollUp()
		}
	case 'T': // SD, scroll down
		for i := 0; i < arg(0, 1); i++ {
			s.reverseIndex()
		}
	case 'm':
		s.setGraphics(params)
	case 'r': // DECSTBM
		top, bottom := arg(0, 1)-1, arg(1, s.Height)-1
		if top < bottom && bottom < s.Height {
			s.scrollTop, s.scrollBottom = top, bottom
			s.setCursor(0, top)
		}
	case 's':
		s.saved = s.cursor
	case 'u':
		s.cursor = s.saved
	case 'h', 'l':
		if private {
			for _, p := range params {
				if p == 7 { // DECAWM, autowrap
					s.autowrap = final == 'h'
				}
			}
		}
	}
}

func argRaw(params []int, i int) int {
	if i < len(params) {
		return params[i]
	}
	return 0
}

// ── Screen operations ───────────────────────────────────────────────────────

func (s *Screen) moveCursor(dx, dy int) {
	s.setCursor(s.cursor.X+dx, s.cursor.Y+dy)
}

func (s *Screen) setCursor(x, y int) {
	s.cursor.X = clamp(x, 0, s.Width-1)
	s.cursor.Y = clamp(y, 0, s.Height-1)
	s.pendingWrap = false
}

func (s *Screen) lineFeed() {
	if s.cursor.Y == s.scrollBottom {
		s.scrollUp()
		return
	}
	if s.cursor.Y < s.Height-1 {
		s.cursor.Y++
	}
}

// scrollUp pushes the top line of the scrolling region off, into scrollback if
// the region is the whole screen.
func (s *Screen) scrollUp() {
	top, bottom := s.scrollTop, s.scrollBottom

	if top == 0 && bottom == s.Height-1 {
		// Only a full-screen scroll produces scrollback. A program scrolling a
		// sub-region — a pager, a TUI pane — is redrawing, not producing new
		// output, and capturing those lines would fill the log with frames.
		line := s.Line(0)
		if len(s.scrollback) < s.maxScroll {
			s.scrollback = append(s.scrollback, line)
		}
	}

	copy(s.grid[top:bottom], s.grid[top+1:bottom+1])
	s.grid[bottom] = blankLine(s.Width)
}

func (s *Screen) reverseIndex() {
	if s.cursor.Y == s.scrollTop {
		top, bottom := s.scrollTop, s.scrollBottom
		copy(s.grid[top+1:bottom+1], s.grid[top:bottom])
		s.grid[top] = blankLine(s.Width)
		return
	}
	if s.cursor.Y > 0 {
		s.cursor.Y--
	}
}

func (s *Screen) eraseDisplay(mode int) {
	switch mode {
	case 0: // cursor to end
		s.eraseLine(0)
		for y := s.cursor.Y + 1; y < s.Height; y++ {
			s.grid[y] = blankLine(s.Width)
		}
	case 1: // start to cursor
		s.eraseLine(1)
		for y := 0; y < s.cursor.Y; y++ {
			s.grid[y] = blankLine(s.Width)
		}
	case 2, 3:
		for y := 0; y < s.Height; y++ {
			s.grid[y] = blankLine(s.Width)
		}
	}
}

func (s *Screen) eraseLine(mode int) {
	line := s.grid[s.cursor.Y]
	switch mode {
	case 0:
		for x := s.cursor.X; x < s.Width; x++ {
			line[x] = Blank
		}
	case 1:
		for x := 0; x <= s.cursor.X && x < s.Width; x++ {
			line[x] = Blank
		}
	case 2:
		s.grid[s.cursor.Y] = blankLine(s.Width)
	}
}

func (s *Screen) eraseChars(n int) {
	line := s.grid[s.cursor.Y]
	for x := s.cursor.X; x < s.cursor.X+n && x < s.Width; x++ {
		line[x] = Blank
	}
}

func (s *Screen) deleteChars(n int) {
	line := s.grid[s.cursor.Y]
	x := s.cursor.X
	if x >= s.Width {
		return
	}
	n = min(n, s.Width-x)
	copy(line[x:], line[x+n:])
	for i := s.Width - n; i < s.Width; i++ {
		line[i] = Blank
	}
}

func (s *Screen) insertChars(n int) {
	line := s.grid[s.cursor.Y]
	x := s.cursor.X
	if x >= s.Width {
		return
	}
	n = min(n, s.Width-x)
	copy(line[x+n:], line[x:])
	for i := x; i < x+n; i++ {
		line[i] = Blank
	}
}

func (s *Screen) insertLines(n int) {
	if s.cursor.Y < s.scrollTop || s.cursor.Y > s.scrollBottom {
		return
	}
	n = min(n, s.scrollBottom-s.cursor.Y+1)
	for i := 0; i < n; i++ {
		copy(s.grid[s.cursor.Y+1:s.scrollBottom+1], s.grid[s.cursor.Y:s.scrollBottom])
		s.grid[s.cursor.Y] = blankLine(s.Width)
	}
}

func (s *Screen) deleteLines(n int) {
	if s.cursor.Y < s.scrollTop || s.cursor.Y > s.scrollBottom {
		return
	}
	n = min(n, s.scrollBottom-s.cursor.Y+1)
	for i := 0; i < n; i++ {
		copy(s.grid[s.cursor.Y:s.scrollBottom], s.grid[s.cursor.Y+1:s.scrollBottom+1])
		s.grid[s.scrollBottom] = blankLine(s.Width)
	}
}

func (s *Screen) setGraphics(params []int) {
	if len(params) == 0 {
		s.current = Blank
		return
	}
	for i := 0; i < len(params); i++ {
		p := params[i]
		switch {
		case p == 0:
			s.current = Blank
		case p == 1:
			s.current.Bold = true
		case p == 4:
			s.current.Underline = true
		case p == 7:
			s.current.Reverse = true
		case p == 22:
			s.current.Bold = false
		case p == 24:
			s.current.Underline = false
		case p == 27:
			s.current.Reverse = false
		case p >= 30 && p <= 37:
			s.current.Fg = p - 30
		case p == 39:
			s.current.Fg = -1
		case p >= 40 && p <= 47:
			s.current.Bg = p - 40
		case p == 49:
			s.current.Bg = -1
		case p >= 90 && p <= 97:
			s.current.Fg = p - 90 + 8
		case p >= 100 && p <= 107:
			s.current.Bg = p - 100 + 8
		case p == 38 || p == 48:
			// Extended colour: 5;n for 256-colour, 2;r;g;b for truecolour.
			if i+1 < len(params) {
				switch params[i+1] {
				case 5:
					if i+2 < len(params) {
						s.setColor(p, params[i+2])
					}
					i += 2
				case 2:
					if i+4 < len(params) {
						s.setColor(p, params[i+2]<<16|params[i+3]<<8|params[i+4])
					}
					i += 4
				}
			}
		}
	}
}

func (s *Screen) setColor(which, value int) {
	if which == 38 {
		s.current.Fg = value
	} else {
		s.current.Bg = value
	}
}

func (s *Screen) reset() {
	for y := range s.grid {
		s.grid[y] = blankLine(s.Width)
	}
	s.cursor.X, s.cursor.Y = 0, 0
	s.current = Blank
	s.scrollTop, s.scrollBottom = 0, s.Height-1
	s.autowrap = true
	s.pendingWrap = false
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
