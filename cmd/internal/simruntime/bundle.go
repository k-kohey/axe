package simruntime

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"howett.net/plist"
)

// bundleIDFromApp fails with ErrInvalidArgument if path is not that of an app.
func bundleIDFromApp(path string) (string, error) {
	infoPlist := filepath.Join(path, "Info.plist")
	data, err := os.ReadFile(infoPlist)
	if err != nil {
		return "", fmt.Errorf("%w: reading app Info.plist: %w", ErrInvalidArgument, err)
	}
	var info struct {
		BundleID string `plist:"CFBundleIdentifier"`
	}
	if _, err := plist.Unmarshal(data, &info); err != nil {
		return "", fmt.Errorf("%w: parsing app Info.plist: %w", ErrInvalidArgument, err)
	}
	if info.BundleID == "" {
		return "", fmt.Errorf("%w: CFBundleIdentifier not found in %s", ErrInvalidArgument, infoPlist)
	}
	return info.BundleID, nil
}

// bundleEntry describes a file of an app bundle. Permissions are left out, because the
// simulator removes the executable bit from libraries when it installs an app.
type bundleEntry struct {
	mode fs.FileMode // type bits only
	size int64
	link string // target of a symbolic link
}

// sameBundle reports whether two app bundles have the same content.
func sameBundle(a, b string) (bool, error) {
	entriesA, err := bundleEntries(a)
	if err != nil {
		return false, err
	}
	entriesB, err := bundleEntries(b)
	if err != nil {
		return false, err
	}
	if len(entriesA) != len(entriesB) {
		return false, nil
	}
	for path, entry := range entriesA {
		if other, ok := entriesB[path]; !ok || entry != other {
			return false, nil
		}
	}
	// Reading everything comes last: a different build mostly has a file of a different size.
	for path, entry := range entriesA {
		if !entry.mode.IsRegular() {
			continue
		}
		if same, err := sameContent(filepath.Join(a, path), filepath.Join(b, path)); err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func bundleEntries(root string) (map[string]bundleEntry, error) {
	entries := make(map[string]bundleEntry)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := bundleEntry{mode: d.Type()}
		switch {
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			entry.size = info.Size()
		case d.Type()&fs.ModeSymlink != 0:
			if entry.link, err = os.Readlink(path); err != nil {
				return err
			}
		}
		entries[rel] = entry
		return nil
	})
	return entries, err
}

func sameContent(a, b string) (bool, error) {
	fileA, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer func() { _ = fileA.Close() }()
	fileB, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer func() { _ = fileB.Close() }()

	bufA, bufB := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		nA, errA := io.ReadFull(fileA, bufA)
		nB, errB := io.ReadFull(fileB, bufB)
		if !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		// ReadFull reports the end as either error, depending on whether it read anything.
		endA := errA == io.EOF || errA == io.ErrUnexpectedEOF
		endB := errB == io.EOF || errB == io.ErrUnexpectedEOF
		switch {
		case endA && endB:
			return true, nil
		case errA != nil && !endA:
			return false, errA
		case errB != nil && !endB:
			return false, errB
		case endA != endB:
			return false, nil
		}
	}
}
