package persist

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxDataFile = 64 << 20

// dataFiles are the lists that MonsDVM keeps on the SD card itself, because they
// would take much memory in RAM. Nothing else there is replaced for the worker.
var dataFiles = []string{"DMRIds.dat", "nxdn.csv", "reflectors.json.gz", "talkgroups.json.gz"}

// SaveElsewhere, if set, does SaveDataFile for files on the SD card. Set it together
// with CommitElsewhere.
var SaveElsewhere func(path string, src *os.File) error

// SaveFile replaces the file path with the content of src, atomically.
func SaveFile(path string, src *os.File) error {
	st := Detect()
	if st.Mode != ModeAlpineDisklessRO || !strings.HasPrefix(filepath.Clean(path), st.MountPoint+"/") {
		return WithWrite(func() error { return replace(path, src) })
	}
	if SaveElsewhere != nil {
		return SaveElsewhere(path, src)
	}
	return onCard(st, path, src)
}

// SaveDataFile is SaveFile for a caller that is not trusted: path must be one of the
// data files on the SD card.
func SaveDataFile(path string, src *os.File) error {
	st := Detect()
	if st.Mode != ModeAlpineDisklessRO || filepath.Dir(path) != st.MountPoint+"/monsdvm" || !slices.Contains(dataFiles, filepath.Base(path)) || filepath.Clean(path) != path {
		return fmt.Errorf("%q is not a data file of MonsDVM", path)
	}
	return onCard(st, path, src)
}

// onCard needs no commit: the file is not in RAM.
func onCard(st Status, path string, src *os.File) error {
	persistMu.Lock()
	defer persistMu.Unlock()
	lock, err := unlockCard(st)
	if err != nil {
		return err
	}
	defer lock()
	return replace(path, src)
}

func replace(path string, src *os.File) error {
	// Only a regular file has a size, and reading it cannot take forever.
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > maxDataFile {
		return errors.New("the new file is empty, too large or not a file")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	defer os.Remove(tmp) // no-op once renamed
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.NewSectionReader(src, 0, fi.Size()))
	if err == nil && n != fi.Size() {
		err = io.ErrUnexpectedEOF
	}
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
