package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/goplus/llar/internal/metainfo"
)

// pack writes srcDir as an LLAR binary artifact at dst.
// The metainfo bytes are written verbatim to .llar/metadata.json.
func pack(srcDir, dst string, data json.RawMessage) error {
	return packFS(os.DirFS(srcDir), dst, data)
}

// packFS writes src as an LLAR binary artifact at dst.
// The metainfo bytes are written verbatim to .llar/metadata.json.
// Symlinks are stored with their original targets, including dangling links.
// A source containing symlinks must implement fs.ReadLinkFS.
func packFS(src fs.FS, dst string, data json.RawMessage) error {
	if !json.Valid(data) {
		return fmt.Errorf("invalid artifact metainfo JSON")
	}
	if strings.HasSuffix(dst, ".zip") {
		return writeZipArtifact(src, dst, data)
	}
	if strings.HasSuffix(dst, ".tar.gz") {
		return writeTarGzArtifact(src, dst, data)
	}
	return fmt.Errorf("unsupported artifact output %q: use .zip or .tar.gz", dst)
}

func writeZipArtifact(src fs.FS, dst string, data json.RawMessage) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()

	w := zip.NewWriter(f)
	defer w.Close()

	if err := packZip(w, src); err != nil {
		return err
	}
	return writeZipMetadata(w, data)
}

func packZip(w *zip.Writer, src fs.FS) error {
	add := func(name string, info fs.FileInfo) error {
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = name
		header.Method = zip.Deflate

		writer, err := w.CreateHeader(header)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := fs.ReadLink(src, name)
			if err != nil {
				return err
			}
			_, err = io.WriteString(writer, target)
			return err
		}
		file, err := src.Open(name)
		if err != nil {
			return err
		}
		if _, err := io.Copy(writer, file); err != nil {
			_ = file.Close()
			return err
		}
		return file.Close()
	}

	return walkFiles(src, add)
}

func writeZipMetadata(w *zip.Writer, data json.RawMessage) error {
	header := &zip.FileHeader{
		Name:   metainfo.File,
		Method: zip.Deflate,
	}
	header.SetMode(0o644)
	writer, err := w.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = writer.Write(data)
	return err
}

func writeTarGzArtifact(src fs.FS, dst string, data json.RawMessage) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()

	gz := gzip.NewWriter(f)
	defer gz.Close()

	tw := tar.NewWriter(gz)
	defer tw.Close()

	if err := packTar(tw, src); err != nil {
		return err
	}
	return writeTarMetadata(tw, data)
}

func packTar(tw *tar.Writer, src fs.FS) error {
	add := func(name string, info fs.FileInfo) error {
		var target string
		if info.Mode()&fs.ModeSymlink != 0 {
			var err error
			target, err = fs.ReadLink(src, name)
			if err != nil {
				return err
			}
		}
		header, err := tar.FileInfoHeader(info, target)
		if err != nil {
			return err
		}
		header.Name = name
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil
		}
		file, err := src.Open(name)
		if err != nil {
			return err
		}
		if _, err := io.Copy(tw, file); err != nil {
			_ = file.Close()
			return err
		}
		return file.Close()
	}

	return walkFiles(src, add)
}

func walkFiles(src fs.FS, add func(string, fs.FileInfo) error) error {
	var walk fs.WalkDirFunc
	walk = func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." || entry.IsDir() {
			return nil
		}
		if name == metainfo.File {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return add(name, info)
	}
	return fs.WalkDir(src, ".", walk)
}

func writeTarMetadata(tw *tar.Writer, data json.RawMessage) error {
	if err := tw.WriteHeader(&tar.Header{
		Name: metainfo.File,
		Mode: 0o644,
		Size: int64(len(data)),
	}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}
