package ticket

import (
	"os"
	"runtime"
	"sync"
)

// ParsedFile includes the identity observed by the caller's reader, if any.
type ParsedFile struct {
	Path   string
	Info   os.FileInfo
	Ticket *Ticket
	Err    error
}

type parseJob struct {
	file ParsedFile
	data []byte
	done chan ParsedFile
}

// ParseFilesOrdered calls visit serially in path order. With a nil reader the
// workers also read the files. Otherwise the caller reads in order, just ahead
// of visit, and only decoding runs in parallel. A reader can skip a file by returning all nil values.
func ParseFilesOrdered(paths []string, read func(string) ([]byte, os.FileInfo, error), visit func(ParsedFile)) {
	parse := func(j parseJob) ParsedFile {
		f := j.file
		if read == nil {
			f.Ticket, f.Err = ParseFile(f.Path)
		} else if f.Err == nil {
			f.Ticket, f.Err = parseFileBytes(f.Path, j.data)
		}
		return f
	}

	// Reuse one result channel per slot. Even if the first file is slow,
	// at most two files per worker can be waiting for their turn.
	workers := min(4, runtime.GOMAXPROCS(0))
	var jobs chan parseJob
	var slots []chan ParsedFile
	if len(paths) >= 16 && workers > 1 {
		jobs = make(chan parseJob, workers)
		slots = make([]chan ParsedFile, 2*workers)
		for i := range slots {
			slots[i] = make(chan ParsedFile, 1)
		}
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for j := range jobs {
					j.done <- parse(j)
				}
			})
		}
		defer func() {
			close(jobs)
			wg.Wait()
		}()
	}

	sent, received := 0, 0
	for _, path := range paths {
		if jobs != nil && sent-received == len(slots) {
			visit(<-slots[received%len(slots)])
			received++
		}
		j := parseJob{file: ParsedFile{Path: path}}
		if read != nil {
			j.data, j.file.Info, j.file.Err = read(path)
			if j.data == nil && j.file.Info == nil && j.file.Err == nil {
				continue
			}
		}
		if jobs == nil {
			visit(parse(j))
			continue
		}
		j.done = slots[sent%len(slots)]
		jobs <- j
		sent++
	}
	for ; received < sent; received++ {
		visit(<-slots[received%len(slots)])
	}
}
