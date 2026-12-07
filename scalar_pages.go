package antlr

import (
	"sync/atomic"
	"unsafe"
)

const scalarPageSize = 1024

// A writer appends under the owning cache's lock. It atomically installs pages
// and replaces full directories. Readers only access elements whose IDs the
// owner has published, and the writer never writes those elements again.
type scalarPages[T any] struct {
	directory atomic.Pointer[[]atomic.Pointer[[]T]]
	length    uint32
	capacity  int
}

func (p *scalarPages[T]) page(index uint32) []T {
	return *(*p.directory.Load())[index].Load()
}

func (p *scalarPages[T]) ensurePage(index uint32, size int) []T {
	directory := p.directory.Load()
	if directory != nil && int(index) < len(*directory) {
		if existing := (*directory)[index].Load(); existing != nil {
			return *existing
		}
	} else {
		var old []atomic.Pointer[[]T]
		if directory != nil {
			old = *directory
		}
		next := make([]atomic.Pointer[[]T], max(4, 2*len(old)))
		for i := range old {
			next[i].Store(old[i].Load())
		}
		directory = &next
		p.directory.Store(directory)
	}
	page := make([]T, size)
	(*directory)[index].Store(&page)
	p.capacity += size
	return page
}

func (p *scalarPages[T]) approxBytes() int64 {
	var elem T
	bytes := int64(p.capacity) * int64(unsafe.Sizeof(elem))
	if directory := p.directory.Load(); directory != nil {
		bytes += int64(unsafe.Sizeof(*directory)) + int64(len(*directory))*int64(unsafe.Sizeof((*[]T)(nil)))
		for i := range *directory {
			if page := (*directory)[i].Load(); page != nil {
				bytes += int64(unsafe.Sizeof(*page))
			}
		}
	}
	return bytes
}

func (p *scalarPages[T]) append(value T) uint32 {
	index := p.length
	p.ensurePage(index/scalarPageSize, scalarPageSize)[index%scalarPageSize] = value
	p.length++
	return index
}

func (p *scalarPages[T]) get(index uint32) T {
	return p.page(index / scalarPageSize)[index%scalarPageSize]
}
