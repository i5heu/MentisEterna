package backup

import (
	"context"
	"io"
)

// contextReader makes cancellation visible to streaming loops even when the
// underlying reader does not accept a context. A blocked Read can only be
// interrupted by the underlying reader itself (for example, an HTTP response
// body whose request carries the same context); no watcher goroutine is left
// behind when that reader does not cooperate.
type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// contextWriter applies the same cooperative cancellation checks to writes.
type contextWriter struct {
	ctx    context.Context
	writer io.Writer
}

func (w *contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}

// contextReadSeeker preserves io.ReadSeeker for S3Store, which hashes and
// rewinds seekable uploads instead of spooling them a second time.
type contextReadSeeker struct {
	ctx    context.Context
	reader io.ReadSeeker
}

func (r *contextReadSeeker) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (r *contextReadSeeker) Seek(offset int64, whence int) (int64, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Seek(offset, whence)
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return io.Copy(
		&contextWriter{ctx: ctx, writer: dst},
		&contextReader{ctx: ctx, reader: src},
	)
}
