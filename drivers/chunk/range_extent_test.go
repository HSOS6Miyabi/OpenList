package chunk

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestChunkExactExtentReader(t *testing.T) {
	source := bytes.NewReader([]byte("abcdef"))
	got, err := io.ReadAll(&exactChunkExtentReader{reader: source, remaining: 2})
	if err != nil || string(got) != "ab" || source.Len() != 4 {
		t.Fatalf("bounded extent got=%q remaining-source=%d err=%v", got, source.Len(), err)
	}
	// A short part is not equivalent to an ordinary part EOF. The following
	// part must not be consumed to make up the requested length.
	next := bytes.NewReader([]byte("xyz"))
	got, err = io.ReadAll(io.MultiReader(&exactChunkExtentReader{reader: bytes.NewReader([]byte("a")), remaining: 2}, next))
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(got) != "a" || next.Len() != 3 {
		t.Fatalf("short extent got=%q next=%d err=%v", got, next.Len(), err)
	}
}
