package transcript

import (
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	maxZstdWindow = 32 << 20
	maxZstdMemory = 64 << 20
)

var decoders sync.Pool

// NewZstdReader wraps r in a pooled single-threaded bounded zstd decoder. Callers must invoke the returned close func.
func NewZstdReader(r io.Reader) (io.Reader, func(), error) {
	var dec *zstd.Decoder
	if v := decoders.Get(); v != nil {
		dec = v.(*zstd.Decoder)
		if err := dec.Reset(r); err != nil {
			dec.Close()
			return nil, func() {}, err
		}
	} else {
		var err error
		dec, err = zstd.NewReader(r,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(maxZstdWindow),
			zstd.WithDecoderMaxMemory(maxZstdMemory),
		)
		if err != nil {
			return nil, func() {}, err
		}
	}
	var once sync.Once
	return dec, func() {
		once.Do(func() {
			if dec.Reset(nil) == nil {
				decoders.Put(dec)
			} else {
				dec.Close()
			}
		})
	}, nil
}

// OpenRollout returns a streaming reader for f, decompressing through the shared zstd pool when f.Name() ends in .zst.
func OpenRollout(f *os.File) (io.Reader, func(), error) {
	if f == nil {
		return nil, func() {}, errors.New("usagezst: nil file")
	}
	if !strings.HasSuffix(f.Name(), ".zst") {
		return f, func() {}, nil
	}
	return NewZstdReader(f)
}
