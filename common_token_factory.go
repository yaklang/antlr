// Copyright (c) 2012-2022 The ANTLR Project. All rights reserved.
// Use of this file is governed by the BSD 3-clause license that
// can be found in the LICENSE.txt file in the project root.

package antlr

// TokenFactory creates CommonToken objects.
type TokenFactory interface {
	Create(source *TokenSourceCharStreamPair, ttype int, text string, channel, start, stop, line, column int) Token
}

// CommonTokenFactory is the default TokenFactory implementation.
type CommonTokenFactory struct {
	// copyText indicates whether CommonToken.setText should be called after
	// constructing tokens to explicitly set the text. This is useful for cases
	// where the input stream might not be able to provide arbitrary substrings of
	// text from the input after the lexer creates a token (e.g. the
	// implementation of CharStream.GetText in UnbufferedCharStream panics an
	// UnsupportedOperationException). Explicitly setting the token text allows
	// Token.GetText to be called at any time regardless of the input stream
	// implementation.
	//
	// The default value is false to avoid the performance and memory overhead of
	// copying text for every token unless explicitly requested.
	copyText bool
}

func NewCommonTokenFactory(copyText bool) *CommonTokenFactory {
	return &CommonTokenFactory{copyText: copyText}
}

// CommonTokenFactoryDEFAULT is the default CommonTokenFactory. It does not
// explicitly copy token text when constructing tokens.
var CommonTokenFactoryDEFAULT = NewCommonTokenFactory(false)

func (c *CommonTokenFactory) Create(source *TokenSourceCharStreamPair, ttype int, text string, channel, start, stop, line, column int) Token {
	t := NewCommonToken(source, ttype, channel, start, stop)

	t.line = line
	t.column = column

	if text != "" {
		t.SetText(text)
	} else if c.copyText && source.charStream != nil {
		t.SetText(source.charStream.GetTextFromInterval(NewInterval(start, stop)))
	}

	return t
}

func (c *CommonTokenFactory) createThin(ttype int, text string) Token {
	t := NewCommonToken(nil, ttype, TokenDefaultChannel, -1, -1)
	t.SetText(text)

	return t
}

// ArenaTokenFactory allocates CommonToken values out of reusable contiguous
// slabs to avoid per-token heap allocations on large lexing runs. Emitted
// tokens remain *CommonToken values and are safe to type-assert as such.
//
// Use a separate factory per concurrent lexer. Call Reset only after all
// tokens from the previous input are no longer needed.
type ArenaTokenFactory struct {
	slabs    [][]CommonToken
	slabIdx  int
	offset   int
	slabSize int
	copyText bool
}

// NewArenaTokenFactory returns a slab-backed TokenFactory. The first slab is
// sized from the input when available, up to slabSize if it is positive.
// Without an input size or a positive slabSize, it starts with 512 slots.
func NewArenaTokenFactory(slabSize int) *ArenaTokenFactory {
	return &ArenaTokenFactory{
		slabSize: slabSize,
	}
}

// SetCopyText configures whether token text is eagerly copied from CharStream
// when Create receives an empty text argument.
func (a *ArenaTokenFactory) SetCopyText(copyText bool) {
	a.copyText = copyText
}

const maxRetainedArenaTokens = 4096

// Reset clears populated slots in previously used slabs and rewinds the arena
// cursor so backing slabs can be reused without retaining unbounded references.
func (a *ArenaTokenFactory) Reset() {
	for i := 0; i < len(a.slabs); i++ {
		used := len(a.slabs[i])
		if i == a.slabIdx {
			used = a.offset
		} else if i > a.slabIdx {
			break
		}
		if used > 0 {
			clear(a.slabs[i][:used])
		}
	}
	if len(a.slabs) > 1 {
		totalSlots := 0
		keep := len(a.slabs)
		for i := 0; i < len(a.slabs); i++ {
			totalSlots += len(a.slabs[i])
			if totalSlots >= maxRetainedArenaTokens {
				keep = i + 1
				break
			}
		}
		if keep < len(a.slabs) {
			clear(a.slabs[keep:])
			a.slabs = a.slabs[:keep]
		}
	}
	a.slabIdx = 0
	a.offset = 0
}

func (a *ArenaTokenFactory) alloc(source *TokenSourceCharStreamPair, start int) *CommonToken {
	if a.slabIdx < len(a.slabs) {
		slab := a.slabs[a.slabIdx]
		if a.offset < len(slab) {
			t := &slab[a.offset]
			a.offset++
			return t
		}
		a.slabIdx++
		a.offset = 0
		if a.slabIdx < len(a.slabs) {
			slab = a.slabs[a.slabIdx]
			t := &slab[0]
			a.offset = 1
			return t
		}
	}
	inputSize := -1
	if source != nil {
		input := source.charStream
		if input == nil && source.tokenSource != nil {
			input = source.tokenSource.GetInputStream()
		}
		if input != nil {
			inputSize = input.Size()
		}
	}
	var nextCap int
	if n := len(a.slabs); n > 0 {
		prev := len(a.slabs[n-1])
		// A live token pins its entire slab, so bound partially filled tails.
		nextCap = max(prev, min(prev, 256)*2)
		if start >= 0 && start <= inputSize {
			nextCap = min(nextCap, max(16, (inputSize-start)/3+1))
		}
	} else if inputSize >= 0 {
		nextCap = min(max(inputSize/4, 32), 2048)
		if a.slabSize > 0 {
			nextCap = min(nextCap, a.slabSize)
		}
	} else if a.slabSize > 0 {
		nextCap = a.slabSize
	} else {
		nextCap = 512
	}
	slab := make([]CommonToken, nextCap)
	a.slabs = append(a.slabs, slab)
	a.slabIdx = len(a.slabs) - 1
	a.offset = 1
	return &slab[0]
}

func (a *ArenaTokenFactory) Create(source *TokenSourceCharStreamPair, ttype int, text string, channel, start, stop, line, column int) Token {
	t := a.alloc(source, start)
	t.source = source
	t.tokenType = ttype
	t.channel = channel
	t.start = start
	t.stop = stop
	t.tokenIndex = -1
	t.line = line
	t.column = column
	if text != "" {
		t.text = text
	} else if a.copyText && source != nil && source.charStream != nil {
		t.text = source.charStream.GetTextFromInterval(NewInterval(start, stop))
	} else {
		t.text = ""
	}
	return t
}
