// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

import (
	"bufio"
	"io"
	"math"
	"unicode/utf8"
)

const (
	utf8CheckpointShift = 6
	utf8CheckpointStep  = 1 << utf8CheckpointShift // 64 runes per byte-offset checkpoint
)

type InputStream struct {
	name        string
	index       int
	data        []rune
	str         string
	ascii       bool
	checkpoints []uint32
	cachedRune  int
	cachedByte  int
	size        int
}

// NewIoStream creates a new input stream from the given io.Reader reader.
// Note that the reader is read completely into memory and so it must actually
// have a stopping point - you cannot pass in a reader on an open-ended source such
// as a socket for instance.
func NewIoStream(reader io.Reader) *InputStream {

	rReader := bufio.NewReader(reader)

	is := &InputStream{
		name:  "<empty>",
		index: 0,
	}

	// Pre-build the buffer and read runes reasonably efficiently given that
	// we don't exactly know how big the input is.
	//
	is.data = make([]rune, 0, 512)
	for {
		r, _, err := rReader.ReadRune()
		if err != nil {
			break
		}
		is.data = append(is.data, r)
	}
	is.size = len(is.data) // number of runes
	return is
}

// NewInputStream creates a new input stream from the given string.
// Pure ASCII strings avoid []rune decoding altogether, and valid UTF-8 strings
// use a compact byte-offset checkpoint index (64 runes/entry) instead of []rune.
func NewInputStream(data string) *InputStream {
	if isASCIIString(data) {
		return &InputStream{
			name:  "<empty>",
			str:   data,
			ascii: true,
			size:  len(data),
		}
	}

	if uint64(len(data)) <= math.MaxUint32 {
		checkpoints := make([]uint32, 0, (len(data)>>utf8CheckpointShift)+1)
		runeCount := 0
		invalidUTF8 := false
		for i := 0; i < len(data); {
			if (runeCount & (utf8CheckpointStep - 1)) == 0 {
				checkpoints = append(checkpoints, uint32(i))
			}
			if data[i] < utf8.RuneSelf {
				i++
				runeCount++
				continue
			}
			r, w := utf8.DecodeRuneInString(data[i:])
			if r == utf8.RuneError && w == 1 {
				invalidUTF8 = true
				break
			}
			i += w
			runeCount++
		}
		if !invalidUTF8 {
			return &InputStream{
				name:        "<empty>",
				str:         data,
				checkpoints: checkpoints,
				size:        runeCount,
			}
		}
	}

	runes := []rune(data)
	return &InputStream{
		name: "<empty>",
		data: runes,
		size: len(runes),
	}
}

func (is *InputStream) reset() {
	is.index = 0
	is.cachedRune = 0
	is.cachedByte = 0
}

func (is *InputStream) byteOffset(runeIdx int) int {
	if runeIdx <= 0 {
		return 0
	}
	if runeIdx >= is.size {
		return len(is.str)
	}
	if runeIdx == is.cachedRune {
		return is.cachedByte
	}
	var pos, cur int
	if runeIdx > is.cachedRune && runeIdx-is.cachedRune <= 16 {
		cur = is.cachedRune
		pos = is.cachedByte
	} else {
		cpIdx := runeIdx >> utf8CheckpointShift
		pos = int(is.checkpoints[cpIdx])
		cur = cpIdx << utf8CheckpointShift
	}
	for cur < runeIdx {
		if is.str[pos] < utf8.RuneSelf {
			pos++
			cur++
			continue
		}
		_, w := utf8.DecodeRuneInString(is.str[pos:])
		pos += w
		cur++
	}
	is.cachedRune = runeIdx
	is.cachedByte = pos
	return pos
}

// Consume moves the input pointer to the next character in the input stream
func (is *InputStream) Consume() {
	if is.index >= is.size {
		// assert is.LA(1) == TokenEOF
		panic("cannot consume EOF")
	}
	is.index++
}

// LA returns the character at the given offset from the start of the input stream
func (is *InputStream) LA(offset int) int {

	if offset == 0 {
		return 0 // nil
	}
	if offset < 0 {
		offset++ // e.g., translate LA(-1) to use offset=0
	}
	pos := is.index + offset - 1

	if pos < 0 || pos >= is.size { // invalid
		return TokenEOF
	}

	if is.ascii {
		return int(is.str[pos])
	}
	if len(is.str) > 0 && is.data == nil {
		bOff := is.byteOffset(pos)
		if b := is.str[bOff]; b < utf8.RuneSelf {
			return int(b)
		}
		r, _ := utf8.DecodeRuneInString(is.str[bOff:])
		return int(r)
	}

	return int(is.data[pos])
}

// LT returns the character at the given offset from the start of the input stream
func (is *InputStream) LT(offset int) int {
	return is.LA(offset)
}

// Index returns the current offset in to the input stream
func (is *InputStream) Index() int {
	return is.index
}

// Size returns the total number of characters in the input stream
func (is *InputStream) Size() int {
	return is.size
}

// Mark does nothing here as we have entire buffer
func (is *InputStream) Mark() int {
	return -1
}

// Release does nothing here as we have entire buffer
func (is *InputStream) Release(_ int) {
}

// Seek the input point to the provided index offset
func (is *InputStream) Seek(index int) {
	if index <= is.index {
		is.index = index // just jump don't update stream state (line,...)
		return
	}
	// seek forward
	is.index = intMin(index, is.size)
}

// GetText returns the text from the input stream from the start to the stop index
func (is *InputStream) GetText(start int, stop int) string {
	if is.size == 0 {
		return ""
	}
	if stop >= is.size {
		stop = is.size - 1
	}
	if start >= is.size || stop < start {
		return ""
	}
	if start < 0 {
		start = 0
	}

	if is.ascii {
		return is.str[start : stop+1]
	}
	if len(is.str) > 0 && is.data == nil {
		startByte := is.byteOffset(start)
		stopByte := is.byteOffset(stop + 1)
		return is.str[startByte:stopByte]
	}

	return string(is.data[start : stop+1])
}

// GetTextFromTokens returns the text from the input stream from the first character of the start token to the last
// character of the stop token
func (is *InputStream) GetTextFromTokens(start, stop Token) string {
	if start != nil && stop != nil {
		return is.GetTextFromInterval(NewInterval(start.GetTokenIndex(), stop.GetTokenIndex()))
	}

	return ""
}

func (is *InputStream) GetTextFromInterval(i Interval) string {
	return is.GetText(i.Start, i.Stop)
}

func (*InputStream) GetSourceName() string {
	return "Obtained from string"
}

// String returns the entire input stream as a string
func (is *InputStream) String() string {
	if len(is.str) > 0 && is.data == nil {
		return is.str
	}
	return string(is.data)
}
