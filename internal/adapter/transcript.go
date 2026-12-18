package adapter

import (
	"bufio"
	"io"
	"os"
)

// TranscriptReader starts at the last complete record. A nil reader with
// no error means that the file has not grown since the previous poll.
func TranscriptReader(f *os.File, offset int64) (*bufio.Reader, error) {
	size := int64(1 << 20)
	if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
		if st.Size() == offset {
			return nil, nil
		}
		size = min(size, max(4096, st.Size()-offset))
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return bufio.NewReaderSize(f, int(size)), nil
}
