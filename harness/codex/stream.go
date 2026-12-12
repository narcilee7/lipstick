package codex

import (
	"io"
)

// rwc adapts separate process pipes into the io.ReadWriteCloser that
// jsonrpc2's ObjectStream expects.
type rwc struct {
	r      io.Reader
	w      io.Writer
	closer func() error
}

func (c *rwc) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *rwc) Write(p []byte) (int, error) { return c.w.Write(p) }

func (c *rwc) Close() error {
	if c.closer != nil {
		return c.closer()
	}
	return nil
}
