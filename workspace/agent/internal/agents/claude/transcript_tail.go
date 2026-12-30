package claude

import (
	"bytes"
	"io"
	"os"
	"slices"
	"sync"
	"time"
	"unsafe"
)

// polledFile is the complete lines of one transcript, kept between the polls of an open
// conversation. claude appends to a transcript, so a poll needs only what came since the last one;
// loading all of a 100 MB file for each made the Agent read 131 MB/s (#7430).
//
// Each read is kept as a block of its own and lines point into the blocks: growing one buffer would
// leave the old one alive behind the lines already handed out.
type polledFile struct {
	mu    sync.Mutex
	info  os.FileInfo // as of the last read
	off   int64       // end of the last complete line
	tail  []byte      // up to polledTail bytes before off
	lines [][]byte    // appended to and never changed: callers hold prefixes of it

	// guarded by polledMu
	size int64
	used time.Time
}

const (
	// polledTail is compared before an append is believed. claude also takes a line back out of a
	// transcript in place; that moves every byte behind it, so the end shows it wherever it was.
	polledTail = 64 << 10
	// polledIdle is how long the lines outlive the last poll: a conversation nobody looks at must
	// not hold its transcript in memory.
	polledIdle = time.Minute
)

// polledBytes bounds what is kept over all files. A transcript that does not fit is read whole on
// every poll.
var polledBytes int64 = 256 << 20

var (
	polledMu    sync.Mutex
	polledFiles = map[string]*polledFile{} // by path
	polledTimer *time.Timer                // set while polledFiles is not empty
)

// transcriptBytesRead is told how much a poll read; tests count it.
var transcriptBytesRead = func(int) {}

// TranscriptPoll is TranscriptRead for a caller that comes back every second or so: it remembers the
// lines and reads only the new ones. They are shared with other callers and must not be written to.
func TranscriptPoll(sid string) (lines [][]byte, path string, matched []string) {
	matched = jsonlByMtime(sid)
	lines, path, _ = readConversationWith(matched, readPolled)
	return lines, path, matched
}

// readPolled returns what readJSONLLinesErr returns for p.
func readPolled(p string) ([][]byte, error) {
	f := polledFileOf(p)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.refresh(p); err != nil {
		f.forget()
		dropPolled(p, f)
		return nil, err
	}
	lines := slices.Clip(f.lines)
	size := f.off + int64(cap(f.lines))*int64(unsafe.Sizeof([]byte(nil))) // the text and the slices into it
	if !keepPolled(p, f, size) {
		f.forget() // a caller already waiting for it reads the file again
	}
	return lines, nil
}

func (f *polledFile) forget() { f.info, f.off, f.tail, f.lines = nil, 0, nil, nil }

func (f *polledFile) refresh(p string) error {
	r, err := os.Open(p)
	if err != nil {
		return err
	}
	defer r.Close()
	fi, err := r.Stat()
	if err != nil {
		return err
	}
	if f.info != nil {
		same := os.SameFile(f.info, fi)
		if same && fi.Size() == f.info.Size() && fi.ModTime().Equal(f.info.ModTime()) {
			return nil
		}
		// A file of the same size with another time was rewritten, not appended to.
		if !same || fi.Size() <= f.info.Size() || !f.endsAsBefore(r) {
			f.forget()
		}
	}
	// Only up to the size seen above, so that info never claims less than what was read.
	b := make([]byte, fi.Size()-f.off)
	n, err := io.ReadFull(io.NewSectionReader(r, f.off, int64(len(b))), b)
	transcriptBytesRead(n)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF { // shorter: truncated meanwhile
		return err
	}
	b = b[:n]
	b = b[:bytes.LastIndexByte(b, '\n')+1] // a line still being written is not one yet
	f.lines = appendLines(f.lines, b)
	f.off += int64(len(b))
	if len(b) >= polledTail {
		f.tail = bytes.Clone(b[len(b)-polledTail:])
	} else {
		t := slices.Concat(f.tail, b)
		f.tail = bytes.Clone(t[max(0, len(t)-polledTail):])
	}
	f.info = fi
	return nil
}

// endsAsBefore reports whether the bytes before off are still the ones read there.
func (f *polledFile) endsAsBefore(r io.ReaderAt) bool {
	b := make([]byte, len(f.tail))
	n, err := r.ReadAt(b, f.off-int64(len(b)))
	transcriptBytesRead(n)
	return n == len(b) && (err == nil || err == io.EOF) && bytes.Equal(b, f.tail)
}

// appendLines appends the non-blank lines of b, which they point into.
func appendLines(lines [][]byte, b []byte) [][]byte {
	for ln := range bytes.SplitSeq(b, []byte("\n")) {
		if len(bytes.TrimSpace(ln)) > 0 {
			lines = append(lines, slices.Clip(ln))
		}
	}
	return lines
}

func polledFileOf(p string) *polledFile {
	polledMu.Lock()
	defer polledMu.Unlock()
	f := polledFiles[p]
	if f == nil {
		f = &polledFile{}
		polledFiles[p] = f
	}
	f.used = time.Now()
	if polledTimer == nil {
		polledTimer = time.AfterFunc(polledIdle, sweepPolled)
	}
	return f
}

func dropPolled(p string, f *polledFile) {
	polledMu.Lock()
	defer polledMu.Unlock()
	if polledFiles[p] == f {
		delete(polledFiles, p)
	}
}

// keepPolled records f's size and drops the files polled longest ago until the rest fits. It
// reports whether f is still kept.
func keepPolled(p string, f *polledFile, size int64) bool {
	polledMu.Lock()
	defer polledMu.Unlock()
	if polledFiles[p] != f {
		return false
	}
	f.size = size
	if size > polledBytes {
		delete(polledFiles, p)
		return false
	}
	for {
		total, oldest := int64(0), ""
		for q, o := range polledFiles {
			total += o.size
			if q != p && (oldest == "" || o.used.Before(polledFiles[oldest].used)) {
				oldest = q
			}
		}
		if total <= polledBytes || oldest == "" {
			return true
		}
		delete(polledFiles, oldest)
	}
}

func sweepPolled() {
	polledMu.Lock()
	defer polledMu.Unlock()
	for p, f := range polledFiles {
		if time.Since(f.used) >= polledIdle {
			delete(polledFiles, p)
		}
	}
	polledTimer = nil
	if len(polledFiles) > 0 {
		polledTimer = time.AfterFunc(polledIdle, sweepPolled)
	}
}
