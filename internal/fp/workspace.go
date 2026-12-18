package fp

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"slices"
)

// Workspace maintains the same fingerprint as MapFP across a series of edits.
// Files are hashed in path order, followed by shell markers in arrival order.
type Workspace struct {
	paths   []string
	files   map[string][]byte
	markers []byte
	digest  hash.Hash
	sum     string
}

// Apply processes writes before deletions. An empty marker adds no shell event.
func (w *Workspace) Apply(writes map[string]string, deleted []string, marker string) string {
	if w.digest == nil {
		w.files = make(map[string][]byte)
		w.digest = sha256.New()
		w.digest.Write([]byte("ws\x00"))
	} else if len(writes) == 0 && len(deleted) == 0 && marker == "" {
		return w.sum
	}

	// Append new paths directly when they follow the hashed prefix. A file
	// change before an existing path or marker invalidates the digest.
	start := len(w.paths)
	rebuild := false
	sortPaths := false
	for path, value := range writes {
		if prev, exists := w.files[path]; exists {
			if string(prev[len(path)+1:len(prev)-1]) == value {
				continue
			}
			rebuild = true
		} else if n := len(w.paths); n > 0 && path < w.paths[n-1] && len(writes) == 1 {
			i, _ := slices.BinarySearch(w.paths, path)
			w.paths = slices.Insert(w.paths, i, path)
			rebuild = true
		} else {
			if n := len(w.paths); n > 0 && path < w.paths[n-1] {
				sortPaths = true
			}
			w.paths = append(w.paths, path)
			rebuild = rebuild || len(w.markers) > 0
		}
		w.files[path] = []byte(path + "=" + value + "\n")
	}
	if len(deleted) > 0 {
		for _, path := range deleted {
			delete(w.files, path)
		}
		w.paths = slices.DeleteFunc(w.paths, func(path string) bool { return w.files[path] == nil })
		rebuild = true
	}
	if !rebuild && start == len(w.paths) && marker == "" && w.sum != "" {
		return w.sum
	}
	if sortPaths {
		slices.Sort(w.paths)
		rebuild = true
	}
	if rebuild {
		start = 0
		w.digest.Reset()
		w.digest.Write([]byte("ws\x00"))
	}
	for _, path := range w.paths[start:] {
		w.digest.Write(w.files[path])
	}
	if rebuild {
		w.digest.Write(w.markers)
	}
	if marker != "" {
		offset := len(w.markers)
		w.markers = append(w.markers, marker...)
		w.markers = append(w.markers, '\n')
		w.digest.Write(w.markers[offset:])
	}
	w.sum = hex.EncodeToString(w.digest.Sum(nil)[:16])
	return w.sum
}
