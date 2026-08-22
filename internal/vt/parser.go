// Package vt implements a VT100/xterm terminal emulator: an escape-sequence
// parser and the screen model it drives.
//
// This exists because "diff two terminal recordings" is not a text problem.
// The bytes in a recording are not what the user saw; they are instructions for
// producing what the user saw. Two runs that displayed exactly the same thing
// can differ wildly at the byte level — a progress bar redrawn with \r versus
// one redrawn with a cursor-position sequence, a spinner that happened to be on
// a different frame, colour emitted as `\x1b[31m` in one run and `\x1b[0;31m`
// in the other.
//
// Diffing the bytes reports all of that as difference. Diffing the *screen* —
// what was actually on it, cell by cell — reports none of it, and reports the
// one line where the build actually failed.
//
// So the bytes have to be interpreted, which means a real terminal emulator.
//
// The parser follows the state machine Paul Williams derived from the DEC VT500
// series (https://vt100.net/emu/dec_ansi_parser), which is the reference
// everyone building one of these ends up at. Its virtue is that it is total:
// every byte in every state has a defined transition, so malformed input — and
// a recording of a crashed program is full of malformed input — moves the
// parser somewhere sensible instead of wedging it.
package vt

// State is a parser state from the DEC ANSI state machine.
type State int

const (
	StateGround State = iota
	StateEscape
	StateEscapeIntermediate
	StateCSIEntry
	StateCSIParam
	StateCSIIntermediate
	StateCSIIgnore
	StateOSCString
	StateDCSEntry
	StateDCSParam
	StateDCSIntermediate
	StateDCSPassthrough
	StateDCSIgnore
	StateSOSPMAPCString
)

// Handler receives the parsed events.
type Handler interface {
	// Print a printable character.
	Print(r rune)
	// Execute a C0 or C1 control character.
	Execute(b byte)
	// CSI dispatch: parameters, intermediates and a final byte.
	CSI(params []int, intermediates []byte, final byte)
	// ESC dispatch.
	ESC(intermediates []byte, final byte)
	// OSC dispatch, with the string payload split on ';'.
	OSC(params [][]byte)
}

// Parser is an incremental VT escape-sequence parser.
//
// Feed it bytes as they arrive; it holds whatever state a partial sequence
// needs. A recording chunk can end in the middle of `\x1b[3` and the next chunk
// can start with `1m`, and the parser handles that without the caller thinking
// about it.
type Parser struct {
	state State

	params        []int
	paramCount    int
	currentParam  int
	hasParam      bool
	intermediates []byte
	oscBuffer     []byte

	// UTF-8 decoding state, carried across chunk boundaries.
	utf8Buf   [4]byte
	utf8Len   int
	utf8Need  int
}

const maxParams = 32

// New returns a parser in the ground state.
func New() *Parser {
	return &Parser{
		state:         StateGround,
		params:        make([]int, 0, maxParams),
		intermediates: make([]byte, 0, 4),
		oscBuffer:     make([]byte, 0, 128),
	}
}

// State reports the current parser state. Exposed for tests, which is the only
// honest way to check that a partial sequence left the parser where it should.
func (p *Parser) State() State { return p.state }

// Parse consumes a chunk of bytes.
func (p *Parser) Parse(data []byte, h Handler) {
	for _, b := range data {
		p.advance(b, h)
	}
}

func (p *Parser) advance(b byte, h Handler) {
	// Anywhere-transitions come first: these fire from any state, which is what
	// lets a stream recover when a program is killed mid-sequence.
	switch {
	case b == 0x18 || b == 0x1a: // CAN, SUB
		p.state = StateGround
		p.utf8Len, p.utf8Need = 0, 0
		return
	case b == 0x1b: // ESC
		p.clear()
		p.state = StateEscape
		p.utf8Len, p.utf8Need = 0, 0
		return
	case b >= 0x80 && b <= 0x9f && p.state == StateGround && p.utf8Need == 0:
		// C1 controls, only when we are not mid-UTF-8. A continuation byte
		// (0x80-0xbf) inside a multi-byte rune must not be read as a control.
		if b == 0x9b { // CSI
			p.clear()
			p.state = StateCSIEntry
			return
		}
		if b == 0x9d { // OSC
			p.clear()
			p.state = StateOSCString
			return
		}
		h.Execute(b)
		return
	}

	switch p.state {
	case StateGround:
		p.ground(b, h)

	case StateEscape:
		switch {
		case b < 0x20:
			h.Execute(b)
		case b >= 0x20 && b <= 0x2f:
			p.intermediates = append(p.intermediates, b)
			p.state = StateEscapeIntermediate
		case b == '[':
			p.state = StateCSIEntry
		case b == ']':
			p.state = StateOSCString
		case b == 'P':
			p.state = StateDCSEntry
		case b == 'X' || b == '^' || b == '_':
			p.state = StateSOSPMAPCString
		case b >= 0x30 && b <= 0x7e:
			h.ESC(p.intermediates, b)
			p.state = StateGround
		default:
			p.state = StateGround
		}

	case StateEscapeIntermediate:
		switch {
		case b < 0x20:
			h.Execute(b)
		case b >= 0x20 && b <= 0x2f:
			p.intermediates = append(p.intermediates, b)
		case b >= 0x30 && b <= 0x7e:
			h.ESC(p.intermediates, b)
			p.state = StateGround
		}

	case StateCSIEntry:
		switch {
		case b < 0x20:
			h.Execute(b)
		case b >= 0x30 && b <= 0x39, b == ';':
			p.state = StateCSIParam
			p.param(b)
		case b == ':':
			// Sub-parameters. Recognised and ignored rather than treated as a
			// separator, which would silently change the meaning of a sequence.
			p.state = StateCSIIgnore
		case b >= 0x3c && b <= 0x3f:
			p.intermediates = append(p.intermediates, b)
			p.state = StateCSIParam
		case b >= 0x20 && b <= 0x2f:
			p.intermediates = append(p.intermediates, b)
			p.state = StateCSIIntermediate
		case b >= 0x40 && b <= 0x7e:
			p.dispatchCSI(b, h)
		default:
			p.state = StateCSIIgnore
		}

	case StateCSIParam:
		switch {
		case b < 0x20:
			h.Execute(b)
		case b >= 0x30 && b <= 0x39, b == ';':
			p.param(b)
		case b >= 0x20 && b <= 0x2f:
			p.intermediates = append(p.intermediates, b)
			p.state = StateCSIIntermediate
		case b >= 0x40 && b <= 0x7e:
			p.dispatchCSI(b, h)
		default:
			p.state = StateCSIIgnore
		}

	case StateCSIIntermediate:
		switch {
		case b < 0x20:
			h.Execute(b)
		case b >= 0x20 && b <= 0x2f:
			p.intermediates = append(p.intermediates, b)
		case b >= 0x40 && b <= 0x7e:
			p.dispatchCSI(b, h)
		default:
			p.state = StateCSIIgnore
		}

	case StateCSIIgnore:
		if b >= 0x40 && b <= 0x7e {
			p.state = StateGround
		}

	case StateOSCString:
		switch {
		case b == 0x07: // BEL terminates OSC in xterm
			p.dispatchOSC(h)
		case b == 0x9c: // ST
			p.dispatchOSC(h)
		case b == 0x1b:
			// Handled by the anywhere-transition above; unreachable.
		default:
			if len(p.oscBuffer) < 4096 {
				p.oscBuffer = append(p.oscBuffer, b)
			}
		}

	case StateDCSEntry, StateDCSParam, StateDCSIntermediate,
		StateDCSPassthrough, StateDCSIgnore, StateSOSPMAPCString:
		// Device control strings and the SOS/PM/APC family are consumed and
		// discarded. They carry no screen content, and reproducing sixel or
		// ReGIS is not what this tool is for.
		if b == 0x9c {
			p.state = StateGround
		}
	}
}

func (p *Parser) ground(b byte, h Handler) {
	// Mid-rune: collect continuation bytes.
	if p.utf8Need > 0 {
		if b&0xc0 != 0x80 {
			// Invalid continuation. Emit a replacement for what we had and
			// reprocess this byte as a fresh start, rather than swallowing it.
			p.utf8Len, p.utf8Need = 0, 0
			h.Print('�')
			p.ground(b, h)
			return
		}
		p.utf8Buf[p.utf8Len] = b
		p.utf8Len++
		p.utf8Need--
		if p.utf8Need == 0 {
			h.Print(decodeUTF8(p.utf8Buf[:p.utf8Len]))
			p.utf8Len = 0
		}
		return
	}

	switch {
	case b < 0x20:
		h.Execute(b)
	case b < 0x80:
		h.Print(rune(b))
	case b >= 0xc2 && b <= 0xdf:
		p.utf8Buf[0], p.utf8Len, p.utf8Need = b, 1, 1
	case b >= 0xe0 && b <= 0xef:
		p.utf8Buf[0], p.utf8Len, p.utf8Need = b, 1, 2
	case b >= 0xf0 && b <= 0xf4:
		p.utf8Buf[0], p.utf8Len, p.utf8Need = b, 1, 3
	default:
		h.Print('�')
	}
}

func decodeUTF8(b []byte) rune {
	switch len(b) {
	case 2:
		return rune(b[0]&0x1f)<<6 | rune(b[1]&0x3f)
	case 3:
		return rune(b[0]&0x0f)<<12 | rune(b[1]&0x3f)<<6 | rune(b[2]&0x3f)
	case 4:
		return rune(b[0]&0x07)<<18 | rune(b[1]&0x3f)<<12 | rune(b[2]&0x3f)<<6 | rune(b[3]&0x3f)
	}
	return '�'
}

func (p *Parser) param(b byte) {
	if b == ';' {
		p.pushParam()
		return
	}
	if p.currentParam > 65535 {
		return // clamp rather than overflow
	}
	p.currentParam = p.currentParam*10 + int(b-'0')
	p.hasParam = true
}

func (p *Parser) pushParam() {
	if len(p.params) < maxParams {
		p.params = append(p.params, p.currentParam)
	}
	p.currentParam = 0
	p.hasParam = false
}

func (p *Parser) dispatchCSI(final byte, h Handler) {
	if p.hasParam || len(p.params) > 0 {
		p.pushParam()
	}
	h.CSI(p.params, p.intermediates, final)
	p.state = StateGround
	p.clear()
}

func (p *Parser) dispatchOSC(h Handler) {
	var parts [][]byte
	start := 0
	for i, b := range p.oscBuffer {
		if b == ';' {
			parts = append(parts, p.oscBuffer[start:i])
			start = i + 1
		}
	}
	parts = append(parts, p.oscBuffer[start:])
	h.OSC(parts)
	p.state = StateGround
	p.clear()
}

func (p *Parser) clear() {
	p.params = p.params[:0]
	p.intermediates = p.intermediates[:0]
	p.oscBuffer = p.oscBuffer[:0]
	p.currentParam = 0
	p.hasParam = false
}
