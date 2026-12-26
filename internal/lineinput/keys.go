package lineinput

import (
	"context"
	"io"
	"strconv"
	"strings"
	"time"
)

// KeyKind identifies a decoded terminal keystroke.
type KeyKind int

const (
	KeyNone KeyKind = iota
	KeyRune
	KeyEnter
	KeyAltEnter
	KeyBackspace
	KeyDelete
	KeyTab
	KeyBackTab
	KeyEscape
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPageUp
	KeyPageDown
	KeyWordLeft
	KeyWordRight
	KeyCtrlA
	KeyCtrlB
	KeyCtrlC
	KeyCtrlD
	KeyCtrlE
	KeyCtrlF
	KeyCtrlK
	KeyCtrlL
	KeyCtrlN
	KeyCtrlP
	KeyCtrlR
	KeyCtrlU
	KeyCtrlW
	KeyPasteStart
	KeyPasteEnd
	KeyMouse
	KeyPosition
)

// Key represents a single decoded key event from raw terminal input.
type Key struct {
	Kind KeyKind
	Rune rune
	// Mouse and cursor reports use zero-based terminal cell coordinates.
	X, Y, Button int
	Release      bool
}

// KeyDecoder reads UTF-8 runes and ANSI/VT escape sequences from a shared buffer.
type KeyDecoder struct {
	r             *input
	escapePending bool
	// A resize interrupts the wait, never the pending read. The callback
	// runs on the caller's goroutine and must not consume input.
	Resize   <-chan struct{}
	OnResize func()
	// Background results are consumed on the input goroutine. Never redraw
	// from a worker or start a second read on the terminal.
	Redraw   <-chan struct{}
	tick     <-chan time.Time
	OnRedraw func()
	Updates  <-chan struct{}
	OnUpdate func()
	Above    <-chan struct{}
	OnAbove  func()
}

// EscapeTimeout is how long Next holds back a lone ESC to join a split CSI or
// SS3 sequence (such as bracketed paste start) before emitting KeyEscape.
const EscapeTimeout = 25 * time.Millisecond

func (d *KeyDecoder) readRune(ctx context.Context) (rune, bool, error) {
	var escTimer *time.Timer
	var escCh <-chan time.Time
	defer func() {
		if escTimer != nil {
			escTimer.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return 0, false, err // leaves the key to the next reader
		}
		if d.r.loneEscape() {
			return 0x1b, true, nil
		}
		if n := d.r.Buffered(); n > 0 {
			b, _ := d.r.Peek(n)
			if completeKey(b) {
				// A terminal sends Alt and its key together. An ESC that came
				// alone starts a longer sequence, or the rest is another key.
				lone := !d.r.escAt.IsZero() && !escapePrefix(b[1])
				d.r.escAt = time.Time{}
				r, _, err := d.r.ReadRune()
				return r, lone, err
			}
			if len(b) == 1 && b[0] == 0x1b && !d.r.pasting {
				if d.r.escAt.IsZero() {
					d.r.escAt = time.Now().Add(EscapeTimeout)
				}
			} else {
				d.r.escAt = time.Time{}
			}
		}
		if !d.r.escAt.IsZero() && escTimer == nil {
			escTimer = time.NewTimer(max(0, time.Until(d.r.escAt)))
			escCh = escTimer.C
		}
		select {
		case <-ctx.Done():
			return 0, false, ctx.Err()
		case <-escCh:
			escTimer, escCh = nil, nil
		case _, ok := <-d.Resize:
			if !ok {
				d.Resize = nil
			} else if d.OnResize != nil {
				d.OnResize()
			}
		case <-d.tick:
			d.OnRedraw()
		case _, ok := <-d.Redraw:
			if !ok {
				d.Redraw = nil
			} else if d.OnRedraw != nil {
				d.OnRedraw()
			}
		case _, ok := <-d.Updates:
			if !ok {
				d.Updates = nil
			} else if d.OnUpdate != nil {
				d.OnUpdate()
			}
		case <-d.Above:
			d.OnAbove()
		case err := <-d.r.wait():
			d.r.waiting = nil
			if d.r.discarded {
				d.r.discarded = false
				_, _ = d.r.Discard(1)
			}
			if err != nil {
				d.r.escAt = time.Time{}
				b, _ := d.r.Peek(d.r.Reader.Buffered())
				if err == io.EOF && len(b) > 0 && b[0] == 0x1b {
					// Nothing completes this sequence any more.
					_, err = d.r.Discard(len(b))
					return 0x1b, true, err
				}
				return 0, false, err
			}
			if escTimer != nil {
				escTimer.Stop()
				escTimer, escCh = nil, nil
			}
		}
	}
}

// Next reads the next decoded key event.
func (d *KeyDecoder) Next(ctx context.Context) (Key, error) {
	r, lone, err := d.readRune(ctx)
	if err != nil {
		return Key{}, err
	}
	switch r {
	case '\r':
		return Key{Kind: KeyEnter}, nil
	case '\n':
		return Key{Kind: KeyAltEnter}, nil
	case 0x7f, 0x08:
		return Key{Kind: KeyBackspace}, nil
	case '\t':
		return Key{Kind: KeyTab}, nil
	case 0x01:
		return Key{Kind: KeyCtrlA}, nil
	case 0x02:
		return Key{Kind: KeyCtrlB}, nil
	case 0x03:
		return Key{Kind: KeyCtrlC}, nil
	case 0x04:
		return Key{Kind: KeyCtrlD}, nil
	case 0x05:
		return Key{Kind: KeyCtrlE}, nil
	case 0x06:
		return Key{Kind: KeyCtrlF}, nil
	case 0x0b:
		return Key{Kind: KeyCtrlK}, nil
	case 0x0c:
		return Key{Kind: KeyCtrlL}, nil
	case 0x0e:
		return Key{Kind: KeyCtrlN}, nil
	case 0x10:
		return Key{Kind: KeyCtrlP}, nil
	case 0x12:
		return Key{Kind: KeyCtrlR}, nil
	case 0x15:
		return Key{Kind: KeyCtrlU}, nil
	case 0x17:
		return Key{Kind: KeyCtrlW}, nil
	case 0x1b:
		if lone {
			return Key{Kind: KeyEscape}, nil
		}
		return d.decodeEscape()
	}
	if r < 0x20 {
		return Key{Kind: KeyNone}, nil
	}
	return Key{Kind: KeyRune, Rune: r}, nil
}

func (d *KeyDecoder) decodeEscape() (Key, error) {
	if d.r.Buffered() == 0 {
		return Key{Kind: KeyEscape}, nil
	}
	b, err := d.r.ReadByte()
	if err != nil {
		return Key{Kind: KeyEscape}, nil
	}
	switch b {
	case '\r', '\n':
		return Key{Kind: KeyAltEnter}, nil
	case 'b', 'B':
		return Key{Kind: KeyWordLeft}, nil
	case 'f', 'F':
		return Key{Kind: KeyWordRight}, nil
	case 'O':
		return d.decodeSS3()
	case '[':
		return d.decodeCSI()
	default:
		return Key{Kind: KeyEscape}, nil
	}
}

func (d *KeyDecoder) decodeSS3() (Key, error) {
	b, err := d.r.ReadByte()
	if err != nil {
		if err == io.EOF {
			return Key{Kind: KeyEscape}, nil
		}
		return Key{}, err
	}
	switch b {
	case 'A':
		return Key{Kind: KeyUp}, nil
	case 'B':
		return Key{Kind: KeyDown}, nil
	case 'C':
		return Key{Kind: KeyRight}, nil
	case 'D':
		return Key{Kind: KeyLeft}, nil
	case 'H':
		return Key{Kind: KeyHome}, nil
	case 'F':
		return Key{Kind: KeyEnd}, nil
	default:
		return Key{Kind: KeyNone}, nil
	}
}

func (d *KeyDecoder) decodeCSI() (Key, error) {
	var seq strings.Builder
	for range 32 {
		b, err := d.r.ReadByte()
		if err != nil {
			if err == io.EOF {
				return Key{Kind: KeyEscape}, nil
			}
			return Key{}, err
		}
		seq.WriteByte(b)
		if b >= 0x40 && b <= 0x7e {
			k := parseCSI(seq.String())
			if k.Kind == KeyPasteStart || k.Kind == KeyPasteEnd {
				d.r.pasting = k.Kind == KeyPasteStart
			}
			return k, nil
		}
	}
	return Key{Kind: KeyNone}, nil
}

func parseCSI(seq string) Key {
	switch seq {
	case "A":
		return Key{Kind: KeyUp}
	case "B":
		return Key{Kind: KeyDown}
	case "C":
		return Key{Kind: KeyRight}
	case "D":
		return Key{Kind: KeyLeft}
	case "Z":
		return Key{Kind: KeyBackTab}
	case "H", "1~", "7~":
		return Key{Kind: KeyHome}
	case "F", "4~", "8~":
		return Key{Kind: KeyEnd}
	case "3~":
		return Key{Kind: KeyDelete}
	case "5~":
		return Key{Kind: KeyPageUp}
	case "6~":
		return Key{Kind: KeyPageDown}
	case "1;3D", "1;5D", "1;9D":
		return Key{Kind: KeyWordLeft}
	case "1;3C", "1;5C", "1;9C":
		return Key{Kind: KeyWordRight}
	case "13;2u", "27;2;13~":
		return Key{Kind: KeyAltEnter}
	case "200~":
		return Key{Kind: KeyPasteStart}
	case "201~":
		return Key{Kind: KeyPasteEnd}
	default:
		return terminalReport(seq)
	}
}

func terminalReport(seq string) Key {
	if len(seq) < 4 {
		return Key{}
	}
	end, params := seq[len(seq)-1], seq[:len(seq)-1]
	k := Key{Kind: KeyPosition}
	if end == 'M' || end == 'm' {
		if !strings.HasPrefix(params, "<") {
			return Key{}
		}
		button, rest, ok := strings.Cut(params[1:], ";")
		n, err := strconv.ParseUint(button, 10, 8)
		if !ok || err != nil {
			return Key{}
		}
		k.Kind, k.Button, k.Release, params = KeyMouse, int(n), end == 'm', rest
	} else if end != 'R' {
		return Key{}
	}
	first, second, _ := strings.Cut(params, ";")
	a, err1 := strconv.ParseUint(first, 10, 16)
	b, err2 := strconv.ParseUint(second, 10, 16)
	if err1 != nil || err2 != nil || a == 0 || b == 0 {
		return Key{}
	}
	k.X, k.Y = int(a)-1, int(b)-1
	if k.Kind == KeyPosition {
		k.X, k.Y = k.Y, k.X
	}
	return k
}
