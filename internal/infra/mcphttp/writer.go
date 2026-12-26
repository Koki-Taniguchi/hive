package mcphttp

import (
	"bytes"
	"context"
	"io"
)

// CancelWriter returns a writer to dst that gives up once ctx is done. A client
// can stop reading for good, and closing its pipe may not end a blocked write.
// Such a write keeps its goroutine until dst fails or the process exits.
func CancelWriter(ctx context.Context, dst io.Writer) io.Writer {
	return cancelWriter{ctx, dst}
}

type cancelWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w cancelWriter) Write(p []byte) (int, error) {
	if w.ctx.Err() != nil {
		return 0, w.ctx.Err()
	}
	// The caller may reuse p after a write that was given up.
	p = bytes.Clone(p)
	var written int
	var failure error
	done := make(chan struct{})
	go func() {
		defer close(done)
		written, failure = w.dst.Write(p)
	}()
	select {
	case <-done:
		return written, failure
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
}
