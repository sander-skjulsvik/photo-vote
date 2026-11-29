package imaging

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sander-skjulsvik/photo-vote/internal/testimg"
)

// pngHeader returns a valid PNG signature and IHDR chunk claiming the given
// size, bit depth and colour type, with no image data.
func pngHeader(w, h uint32, depth, colorType byte) []byte {
	header := testimg.PNG(image.NewRGBA(image.Rect(0, 0, 1, 1)))[:33]
	binary.BigEndian.PutUint32(header[16:], w)
	binary.BigEndian.PutUint32(header[20:], h)
	header[24], header[25] = depth, colorType
	binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
	return header
}

func TestRejectsImagesTooBigToDecodeFromTheHeader(t *testing.T) {
	// 6000 x 6000 is under MaxPixels, but at 16 bits per channel it would take
	// 288 MB once decoded.
	if _, err := Process(pngHeader(6000, 6000, 16, 6)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("16-bit PNG: err = %v, want ErrTooLarge", err)
	}
	// The same size at 8 bits is 144 MB, which is allowed. It still fails,
	// because there is no image data, but not for being too large.
	if _, err := Process(pngHeader(6000, 6000, 8, 6)); errors.Is(err, ErrTooLarge) {
		t.Error("8-bit PNG of the same size was refused as too large")
	}
}

// memoryCeiling is the most heap one upload may use above what was in use
// before. It leaves room for the rest of the app in a 512 MiB container, with
// a real upload's file of up to 40 MB on top: generated images compress far
// better than photos.
const memoryCeiling = 330 << 20

func TestLargestAllowedImagesStayWithinMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds images of up to 64 MP")
	}
	if raceEnabled {
		t.Skip("too slow with the race detector; CI runs it in a separate step")
	}
	tests := []struct {
		name string
		data func() []byte
	}{
		// About what a 48 MP phone camera writes.
		{"48 MP JPEG", func() []byte { return testimg.JPEG(testimg.Gradient(8064, 6048, 1)) }},
		// MaxPixels, and as many bytes as a JPEG may decode to.
		{"64 MP JPEG", func() []byte { return testimg.JPEG(testimg.Gradient(8000, 8000, 2)) }},
		// The largest 8-bit and 16-bit PNGs that MaxDecodedBytes allows.
		{"50 MP 8-bit PNG", func() []byte { return testimg.PNG(testimg.Gradient(7000, 7150, 3)) }},
		{"25 MP 16-bit PNG", func() []byte { return testimg.PNG(sixteenBit(testimg.Gradient(4900, 5100, 4))) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := tt.data()
			peak, err := peakHeap(len(data), func() error {
				_, err := Process(data)
				return err
			})
			if err != nil {
				t.Fatalf("Process: %v", err)
			}
			t.Logf("input %d MB, peak heap %d MB", len(data)>>20, peak>>20)
			if peak > memoryCeiling {
				t.Errorf("peak heap %d MB, want at most %d MB", peak>>20, memoryCeiling>>20)
			}
		})
	}
}

// peakHeap runs fn and returns the most heap in use while it ran, sampled every
// millisecond, minus what was in use beforehand. The input, inputBytes long, is
// counted as part of the upload, since the handler holds it when Process
// starts. Sampling can miss a short peak, which makes the check more lenient
// but never flaky.
func peakHeap(inputBytes int, fn func() error) (uint64, error) {
	runtime.GC()
	debug.FreeOSMemory()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	base := before.HeapAlloc - uint64(inputBytes)

	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	err := fn()
	close(stop)
	<-done
	return peak.Load() - min(peak.Load(), base), err
}

// sixteenBit converts an image to 16 bits per channel, which is what a 16-bit
// PNG decodes to.
func sixteenBit(src *image.RGBA) *image.NRGBA64 {
	b := src.Bounds()
	dst := image.NewNRGBA64(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := src.RGBAAt(x, y)
			dst.SetNRGBA64(x, y, color.NRGBA64{R: uint16(c.R) * 257, G: uint16(c.G) * 257, B: uint16(c.B) * 257, A: 0xFFFF})
		}
	}
	return dst
}
