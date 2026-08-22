package vt

// Terminal ties a parser to a screen: bytes in, rendered lines out.
type Terminal struct {
	Parser *Parser
	Screen *Screen
}

// NewTerminal returns a terminal of the given size.
func NewTerminal(width, height int) *Terminal {
	return &Terminal{Parser: New(), Screen: NewScreen(width, height)}
}

// Write feeds bytes to the terminal.
func (t *Terminal) Write(data []byte) (int, error) {
	t.Parser.Parse(data, t.Screen)
	return len(data), nil
}

// Lines returns everything that has been displayed: scrollback then visible.
func (t *Terminal) Lines() []string { return t.Screen.Lines() }

// Render returns the whole session as text.
func (t *Terminal) Render() string { return t.Screen.String() }
