package antlr

import "encoding/binary"

// ASCIIInputStream implements CharStream directly over an ASCII string without
// decoding into a []rune slice. Callers must ensure data contains only bytes
// < 0x80 (or construct via NewZeroCopyInputStream).
type ASCIIInputStream struct {
	index int
	data  string
}

var _ CharStream = (*ASCIIInputStream)(nil)

func isASCIIString(s string) bool {
	for len(s) >= 8 {
		if binary.LittleEndian.Uint64([]byte(s[:8]))&0x8080808080808080 != 0 {
			return false
		}
		s = s[8:]
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// NewASCIIInputStream creates a CharStream backed directly by an ASCII string.
func NewASCIIInputStream(data string) *ASCIIInputStream {
	return &ASCIIInputStream{data: data}
}

// NewZeroCopyInputStream returns a zero-copy ASCIIInputStream when data is
// pure 7-bit ASCII, or falls back to NewInputStream for non-ASCII input.
func NewZeroCopyInputStream(data string) CharStream {
	if isASCIIString(data) {
		return NewASCIIInputStream(data)
	}
	return NewInputStream(data)
}

// ResetString rebinds the stream to a new ASCII string and rewinds index to 0.
// Tokens that read their text lazily must be consumed before rebinding.
func (is *ASCIIInputStream) ResetString(data string) {
	is.data = data
	is.index = 0
}

func (is *ASCIIInputStream) reset() {
	is.index = 0
}

func (is *ASCIIInputStream) Consume() {
	if is.index >= len(is.data) {
		panic("cannot consume EOF")
	}
	is.index++
}

func (is *ASCIIInputStream) LA(offset int) int {
	if offset == 0 {
		return 0
	}
	if offset < 0 {
		offset++
	}
	pos := is.index + offset - 1
	if pos < 0 || pos >= len(is.data) {
		return TokenEOF
	}
	return int(is.data[pos])
}

func (is *ASCIIInputStream) LT(offset int) int {
	return is.LA(offset)
}

func (is *ASCIIInputStream) Index() int {
	return is.index
}

func (is *ASCIIInputStream) Size() int {
	return len(is.data)
}

func (is *ASCIIInputStream) Mark() int {
	return -1
}

func (is *ASCIIInputStream) Release(_ int) {
}

func (is *ASCIIInputStream) Seek(index int) {
	if index <= is.index {
		is.index = index
		return
	}
	is.index = intMin(index, len(is.data))
}

func (is *ASCIIInputStream) GetText(start int, stop int) string {
	n := len(is.data)
	if stop >= n {
		stop = n - 1
	}
	if start < 0 || start >= n || stop < start {
		return ""
	}
	return is.data[start : stop+1]
}

func (is *ASCIIInputStream) GetTextFromTokens(start, stop Token) string {
	if start != nil && stop != nil {
		return is.GetTextFromInterval(NewInterval(start.GetTokenIndex(), stop.GetTokenIndex()))
	}
	return ""
}

func (is *ASCIIInputStream) GetTextFromInterval(i Interval) string {
	return is.GetText(i.Start, i.Stop)
}

func (*ASCIIInputStream) GetSourceName() string {
	return "Obtained from string"
}

func (is *ASCIIInputStream) String() string {
	return is.data
}
