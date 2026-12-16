package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	defaultPromptCols   = 80
	escapeReadTimeout   = 50 * time.Millisecond
	ttyReadChunkBytes   = 64
	ttyByteBufferLength = 1024
)

type ttyByte struct {
	b   byte
	err error
}

// ttyLineEditor owns all stdin reads when `threadify agent` runs on an
// interactive TTY. Main prompts temporarily switch stdin into raw mode for
// Up/Down session history and inline editing; cooked mode is restored before
// every turn so SIGINT and approval prompts keep native terminal behavior.
type ttyLineEditor struct {
	fd      int
	in      io.Reader
	out     io.Writer
	bytesCh chan ttyByte
	stop    chan struct{}
	once    sync.Once
	end     sync.Once
	pending *ttyByte

	makeRaw func(fd int) (*term.State, error)
	restore func(fd int, state *term.State) error
	getSize func(fd int) (int, int, error)
}

func newTTYLineEditor(in io.Reader, out io.Writer) *ttyLineEditor {
	f, ok := in.(*os.File)
	if !ok || out == nil {
		return nil
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return nil
	}
	return newTTYLineEditorWithHooks(fd, f, out, term.MakeRaw, term.Restore, term.GetSize)
}

func newTTYLineEditorWithHooks(
	fd int,
	in io.Reader,
	out io.Writer,
	makeRaw func(int) (*term.State, error),
	restore func(int, *term.State) error,
	getSize func(int) (int, int, error),
) *ttyLineEditor {
	return &ttyLineEditor{
		fd:      fd,
		in:      in,
		out:     out,
		bytesCh: make(chan ttyByte, ttyByteBufferLength),
		stop:    make(chan struct{}),
		makeRaw: makeRaw,
		restore: restore,
		getSize: getSize,
	}
}

func (e *ttyLineEditor) start() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		go e.pumpBytes()
	})
}

func (e *ttyLineEditor) pumpBytes() {
	defer close(e.bytesCh)
	var buf [ttyReadChunkBytes]byte
	for {
		n, err := e.in.Read(buf[:])
		if !e.sendChunk(buf[:n]) {
			return
		}
		if err != nil {
			e.sendByte(ttyByte{err: err})
			return
		}
	}
}

func (e *ttyLineEditor) sendChunk(data []byte) bool {
	for _, b := range data {
		if !e.sendByte(ttyByte{b: b}) {
			return false
		}
	}
	return true
}

func (e *ttyLineEditor) sendByte(tb ttyByte) bool {
	select {
	case e.bytesCh <- tb:
		return true
	case <-e.stop:
		return false
	}
}

func (e *ttyLineEditor) Close() {
	if e == nil {
		return
	}
	e.end.Do(func() {
		close(e.stop)
	})
}

func (e *ttyLineEditor) readByte(ctx context.Context) (ttyByte, error) {
	if e.pending != nil {
		tb := *e.pending
		e.pending = nil
		return tb, nil
	}
	e.start()
	select {
	case <-ctx.Done():
		return ttyByte{}, ctx.Err()
	case tb, ok := <-e.bytesCh:
		if !ok {
			return ttyByte{err: io.EOF}, nil
		}
		return tb, nil
	}
}

func (e *ttyLineEditor) readByteWithTimeout(ctx context.Context, timeout time.Duration) (ttyByte, bool, error) {
	if e.pending != nil {
		tb := *e.pending
		e.pending = nil
		return tb, true, nil
	}
	e.start()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ttyByte{}, false, ctx.Err()
	case <-timer.C:
		return ttyByte{}, false, nil
	case tb, ok := <-e.bytesCh:
		if !ok {
			return ttyByte{err: io.EOF}, true, nil
		}
		return tb, true, nil
	}
}

func (e *ttyLineEditor) unreadByte(tb ttyByte) {
	copyByte := tb
	e.pending = &copyByte
}

func (e *ttyLineEditor) consumeTrailingLF() {
	if e.pending != nil {
		if e.pending.err == nil && e.pending.b == '\n' {
			e.pending = nil
		}
		return
	}
	select {
	case tb, ok := <-e.bytesCh:
		if !ok {
			return
		}
		if tb.err != nil || tb.b != '\n' {
			e.unreadByte(tb)
		}
	default:
	}
}

func (e *ttyLineEditor) terminalCols() int {
	if e == nil || e.getSize == nil {
		return defaultPromptCols
	}
	w, _, err := e.getSize(e.fd)
	if err != nil || w <= 0 {
		return defaultPromptCols
	}
	return w
}

// ReadLine reads a newline-delimited line in cooked mode using the same single
// stdin pump so approval and ask_question prompts never race with ReadPrompt.
func (e *ttyLineEditor) ReadLine(ctx context.Context) (string, error) {
	var buf []byte
	for {
		tb, err := e.readByte(ctx)
		if err != nil {
			return "", err
		}
		if tb.err != nil {
			return string(buf), tb.err
		}
		buf = append(buf, tb.b)
		if tb.b == '\n' {
			return string(buf), nil
		}
	}
}

// ReadPrompt enters raw mode on stdin, renders prompt, supports Up/Down
// session history and inline cursor editing, and always restores cooked mode
// before returning.
func (e *ttyLineEditor) ReadPrompt(ctx context.Context, prompt string, promptWidth int, history []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	oldState, err := e.makeRaw(e.fd)
	if err != nil {
		_, _ = io.WriteString(e.out, prompt)
		return e.ReadLine(ctx)
	}
	defer func() {
		_ = e.restore(e.fd, oldState)
	}()

	state := newPromptState(prompt, promptWidth, history, e.terminalCols(), e.out)
	state.render()

	for {
		key, keyErr := e.readKey(ctx)
		if keyErr != nil {
			state.moveToEndRow()
			return "", keyErr
		}
		state.cols = e.terminalCols()
		done, line, resErr := applyPromptKey(state, key)
		if done {
			return line, resErr
		}
	}
}

// --- Key decoding ---

type promptKeyKind int

const (
	keyIgnore promptKeyKind = iota
	keyRune
	keyEnter
	keyBackspace
	keyDelete
	keyLeft
	keyRight
	keyUp
	keyDown
	keyHome
	keyEnd
	keyWordLeft
	keyWordRight
	keyCtrlC
	keyCtrlD
	keyCtrlK
	keyCtrlU
	keyCtrlW
	keyCtrlL
)

type promptKey struct {
	kind promptKeyKind
	r    rune
}

var controlKeyTable = map[byte]promptKeyKind{
	'\r': keyEnter,
	'\n': keyEnter,
	0x01: keyHome,      // Ctrl+A
	0x02: keyLeft,      // Ctrl+B
	0x03: keyCtrlC,     // Ctrl+C
	0x04: keyCtrlD,     // Ctrl+D
	0x05: keyEnd,       // Ctrl+E
	0x06: keyRight,     // Ctrl+F
	0x08: keyBackspace, // Ctrl+H / Backspace
	0x0b: keyCtrlK,     // Ctrl+K
	0x0c: keyCtrlL,     // Ctrl+L
	0x0e: keyDown,      // Ctrl+N
	0x10: keyUp,        // Ctrl+P
	0x15: keyCtrlU,     // Ctrl+U
	0x17: keyCtrlW,     // Ctrl+W
	0x7f: keyBackspace, // DEL
}

func (e *ttyLineEditor) readKey(ctx context.Context) (promptKey, error) {
	tb, err := e.readByte(ctx)
	if err != nil {
		return promptKey{}, err
	}
	if tb.err != nil {
		return promptKey{}, tb.err
	}
	b := tb.b
	if b == '\r' {
		e.consumeTrailingLF()
		return promptKey{kind: keyEnter}, nil
	}
	if b == 0x1b {
		return e.readEscapeKey(ctx)
	}
	if kind, ok := controlKeyTable[b]; ok {
		return promptKey{kind: kind}, nil
	}
	if b >= 0x80 {
		return e.readUTF8Rune(ctx, b)
	}
	if b >= 0x20 {
		return promptKey{kind: keyRune, r: rune(b)}, nil
	}
	return promptKey{kind: keyIgnore}, nil
}

func (e *ttyLineEditor) readEscapeKey(ctx context.Context) (promptKey, error) {
	tb, ok, err := e.readByteWithTimeout(ctx, escapeReadTimeout)
	if err != nil || !ok || tb.err != nil {
		return promptKey{kind: keyIgnore}, err
	}
	switch tb.b {
	case '[':
		return e.readCSIKey(ctx)
	case 'O':
		return e.readSS3Key(ctx)
	case 'b', 'B':
		return promptKey{kind: keyWordLeft}, nil
	case 'f', 'F':
		return promptKey{kind: keyWordRight}, nil
	case 0x7f, 0x08:
		return promptKey{kind: keyCtrlW}, nil
	default:
		return promptKey{kind: keyIgnore}, nil
	}
}

func (e *ttyLineEditor) readCSIKey(ctx context.Context) (promptKey, error) {
	var seq []byte
	for len(seq) < 16 {
		tb, ok, err := e.readByteWithTimeout(ctx, escapeReadTimeout)
		if err != nil || !ok || tb.err != nil {
			return promptKey{kind: keyIgnore}, err
		}
		seq = append(seq, tb.b)
		if tb.b >= 0x40 && tb.b <= 0x7e {
			return decodeCSISequence(string(seq)), nil
		}
	}
	return promptKey{kind: keyIgnore}, nil
}

func (e *ttyLineEditor) readSS3Key(ctx context.Context) (promptKey, error) {
	tb, ok, err := e.readByteWithTimeout(ctx, escapeReadTimeout)
	if err != nil || !ok || tb.err != nil {
		return promptKey{kind: keyIgnore}, err
	}
	return decodeCSISequence(string(tb.b)), nil
}

var csiKeyTable = map[string]promptKeyKind{
	"A":    keyUp,
	"B":    keyDown,
	"C":    keyRight,
	"D":    keyLeft,
	"H":    keyHome,
	"F":    keyEnd,
	"1~":   keyHome,
	"7~":   keyHome,
	"4~":   keyEnd,
	"8~":   keyEnd,
	"3~":   keyDelete,
	"1;5C": keyWordRight,
	"1;3C": keyWordRight,
	"1;5D": keyWordLeft,
	"1;3D": keyWordLeft,
}

func decodeCSISequence(seq string) promptKey {
	if kind, ok := csiKeyTable[seq]; ok {
		return promptKey{kind: kind}
	}
	return promptKey{kind: keyIgnore}
}

func utf8SeqLen(lead byte) int {
	switch {
	case lead&0xe0 == 0xc0:
		return 2
	case lead&0xf0 == 0xe0:
		return 3
	case lead&0xf8 == 0xf0:
		return 4
	default:
		return 1
	}
}

func (e *ttyLineEditor) readUTF8Rune(ctx context.Context, lead byte) (promptKey, error) {
	want := utf8SeqLen(lead)
	buf := make([]byte, 1, want)
	buf[0] = lead
	for len(buf) < want {
		tb, err := e.readByte(ctx)
		if err != nil {
			return promptKey{}, err
		}
		if tb.err != nil {
			return promptKey{kind: keyIgnore}, nil
		}
		buf = append(buf, tb.b)
	}
	r, _ := utf8.DecodeRune(buf)
	if r == utf8.RuneError {
		return promptKey{kind: keyIgnore}, nil
	}
	return promptKey{kind: keyRune, r: r}, nil
}

// --- Edit state & rendering ---

type promptState struct {
	prompt        string
	promptWidth   int
	buf           []rune
	pos           int
	history       []string
	histIdx       int
	draft         []rune
	prevCursorRow int
	cols          int
	out           io.Writer
}

func newPromptState(prompt string, promptWidth int, history []string, cols int, out io.Writer) *promptState {
	if cols <= 0 {
		cols = defaultPromptCols
	}
	return &promptState{
		prompt:      prompt,
		promptWidth: promptWidth,
		history:     history,
		histIdx:     len(history),
		cols:        cols,
		out:         out,
	}
}

func (p *promptState) insertRune(r rune) {
	p.buf = append(p.buf, 0)
	copy(p.buf[p.pos+1:], p.buf[p.pos:])
	p.buf[p.pos] = r
	p.pos++
}

func (p *promptState) backspace() {
	if p.pos == 0 {
		return
	}
	copy(p.buf[p.pos-1:], p.buf[p.pos:])
	p.buf = p.buf[:len(p.buf)-1]
	p.pos--
}

func (p *promptState) deleteForward() {
	if p.pos >= len(p.buf) {
		return
	}
	copy(p.buf[p.pos:], p.buf[p.pos+1:])
	p.buf = p.buf[:len(p.buf)-1]
}

func (p *promptState) moveLeft() {
	if p.pos > 0 {
		p.pos--
	}
}

func (p *promptState) moveRight() {
	if p.pos < len(p.buf) {
		p.pos++
	}
}

func (p *promptState) moveWordLeft() {
	for p.pos > 0 && unicode.IsSpace(p.buf[p.pos-1]) {
		p.pos--
	}
	for p.pos > 0 && !unicode.IsSpace(p.buf[p.pos-1]) {
		p.pos--
	}
}

func (p *promptState) moveWordRight() {
	for p.pos < len(p.buf) && !unicode.IsSpace(p.buf[p.pos]) {
		p.pos++
	}
	for p.pos < len(p.buf) && unicode.IsSpace(p.buf[p.pos]) {
		p.pos++
	}
}

func (p *promptState) deleteWordBack() {
	end := p.pos
	p.moveWordLeft()
	if p.pos == end {
		return
	}
	copy(p.buf[p.pos:], p.buf[end:])
	p.buf = p.buf[:len(p.buf)-(end-p.pos)]
}

func (p *promptState) historyPrev() {
	if len(p.history) == 0 || p.histIdx == 0 {
		return
	}
	if p.histIdx == len(p.history) {
		p.draft = append([]rune(nil), p.buf...)
	}
	p.histIdx--
	p.buf = []rune(p.history[p.histIdx])
	p.pos = len(p.buf)
}

func (p *promptState) historyNext() {
	if p.histIdx >= len(p.history) {
		return
	}
	p.histIdx++
	if p.histIdx == len(p.history) {
		p.buf = append([]rune(nil), p.draft...)
	} else {
		p.buf = []rune(p.history[p.histIdx])
	}
	p.pos = len(p.buf)
}

func (p *promptState) clearLine() {
	p.buf = nil
	p.pos = 0
	p.histIdx = len(p.history)
	p.draft = nil
}

func promptEndRow(totalCols, width int) int {
	if totalCols <= 0 || width <= 0 {
		return 0
	}
	return (totalCols - 1) / width
}

func (p *promptState) moveToEndRow() {
	endRow := promptEndRow(p.promptWidth+len(p.buf), p.cols)
	if down := endRow - p.prevCursorRow; down > 0 {
		fmt.Fprintf(p.out, "\x1b[%dB", down)
	}
}

func (p *promptState) render() {
	var b strings.Builder
	b.WriteByte('\r')
	if p.prevCursorRow > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", p.prevCursorRow)
	}
	b.WriteString("\x1b[J")
	b.WriteString(p.prompt)
	b.WriteString(string(p.buf))

	endRow := promptEndRow(p.promptWidth+len(p.buf), p.cols)
	p.prevCursorRow = p.appendCursorPosition(&b, endRow)
	_, _ = io.WriteString(p.out, b.String())
}

func (p *promptState) appendCursorPosition(b *strings.Builder, endRow int) int {
	if p.pos >= len(p.buf) {
		return endRow
	}
	offset := p.promptWidth + p.pos
	targetRow := offset / p.cols
	targetCol := offset % p.cols
	if up := endRow - targetRow; up > 0 {
		fmt.Fprintf(b, "\x1b[%dA", up)
	}
	b.WriteByte('\r')
	if targetCol > 0 {
		fmt.Fprintf(b, "\x1b[%dC", targetCol)
	}
	return targetRow
}

func applyPromptKey(p *promptState, key promptKey) (bool, string, error) {
	switch key.kind {
	case keyIgnore:
		return false, "", nil
	case keyEnter:
		p.moveToEndRow()
		_, _ = io.WriteString(p.out, "\r\n")
		return true, string(p.buf), nil
	case keyCtrlC:
		return applyPromptCtrlC(p)
	case keyCtrlD:
		return applyPromptCtrlD(p)
	case keyCtrlL:
		_, _ = io.WriteString(p.out, "\x1b[2J\x1b[H")
		p.prevCursorRow = 0
		p.render()
		return false, "", nil
	}
	if applyPromptNavKey(p, key) || applyPromptEditKey(p, key) {
		p.render()
	}
	return false, "", nil
}

func applyPromptCtrlC(p *promptState) (bool, string, error) {
	if len(p.buf) == 0 {
		return true, "", io.EOF
	}
	p.moveToEndRow()
	_, _ = io.WriteString(p.out, "^C\r\n")
	p.clearLine()
	p.prevCursorRow = 0
	p.render()
	return false, "", nil
}

func applyPromptCtrlD(p *promptState) (bool, string, error) {
	if len(p.buf) == 0 {
		return true, "", io.EOF
	}
	p.deleteForward()
	p.render()
	return false, "", nil
}

func applyPromptNavKey(p *promptState, key promptKey) bool {
	switch key.kind {
	case keyLeft:
		p.moveLeft()
	case keyRight:
		p.moveRight()
	case keyHome:
		p.pos = 0
	case keyEnd:
		p.pos = len(p.buf)
	case keyWordLeft:
		p.moveWordLeft()
	case keyWordRight:
		p.moveWordRight()
	case keyUp:
		p.historyPrev()
	case keyDown:
		p.historyNext()
	default:
		return false
	}
	return true
}

func applyPromptEditKey(p *promptState, key promptKey) bool {
	switch key.kind {
	case keyRune:
		p.insertRune(key.r)
	case keyBackspace:
		p.backspace()
	case keyDelete:
		p.deleteForward()
	case keyCtrlK:
		p.buf = p.buf[:p.pos]
	case keyCtrlU:
		p.buf = append([]rune(nil), p.buf[p.pos:]...)
		p.pos = 0
	case keyCtrlW:
		p.deleteWordBack()
	default:
		return false
	}
	return true
}
