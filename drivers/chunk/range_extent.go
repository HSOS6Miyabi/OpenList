package chunk

import "io"

// exactChunkExtentReader keeps a part within its requested logical extent.
// Incomplete underlying reads surface an error before the next part starts.
// It owns neither the link nor the reader; the enclosing closer owns both.
type exactChunkExtentReader struct {
	reader    io.Reader
	remaining int64
}

func (r *exactChunkExtentReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:int(r.remaining)]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	if err == io.EOF && r.remaining != 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}
