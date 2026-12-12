package retention

import (
	"compress/gzip"
	"io"
)

type gzipCodec struct{}

// Gzip returns the standard-library gzip codec.
func Gzip() Codec { return gzipCodec{} }

func (gzipCodec) Suffix() string { return ".gz" }

func (gzipCodec) NewWriter(dst io.Writer) (io.WriteCloser, error) {
	return gzip.NewWriter(dst), nil
}
