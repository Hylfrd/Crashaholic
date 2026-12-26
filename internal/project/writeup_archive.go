package project

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func writeupArchiveName(publication string) string {
	return "writeup-" + publication + ".zip"
}

// publishWriteupArchive packages the exact published Markdown and the asset
// manifest produced by copyWriteupScreenshots. The caller holds p.mu.
func (p *Project) publishWriteupArchive(c Challenge, s Session, publication, rel string, markdown []byte, assets []string) (string, error) {
	tmp, err := os.CreateTemp(c.Dir, ".writeup-package-")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	zw := zip.NewWriter(tmp)
	header := &zip.FileHeader{Name: "writeup.md", Method: zip.Deflate}
	writer, err := zw.CreateHeader(header)
	if err == nil {
		_, err = writer.Write(markdown)
	}
	for _, asset := range assets {
		if err != nil {
			break
		}
		relSlash := filepath.ToSlash(asset)
		if !filepath.IsLocal(filepath.FromSlash(relSlash)) || !strings.HasPrefix(relSlash, "writeup-assets/"+publication+"/") {
			err = errors.New("invalid writeup package manifest entry")
			break
		}
		path := filepath.Join(c.Dir, filepath.FromSlash(relSlash))
		info, statErr := os.Lstat(path)
		if statErr != nil {
			err = statErr
			break
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 8<<20 {
			err = errors.New("invalid writeup package asset")
			break
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			err = openErr
			break
		}
		entry, createErr := zw.CreateHeader(&zip.FileHeader{Name: relSlash, Method: zip.Deflate})
		if createErr == nil {
			_, createErr = io.Copy(entry, in)
		}
		_ = in.Close()
		if createErr != nil {
			err = createErr
		}
	}
	if closeErr := zw.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = errors.Join(tmp.Sync(), tmp.Close())
	} else {
		_ = tmp.Close()
	}
	if err != nil {
		return "", err
	}

	final := filepath.Join(c.Dir, rel)
	if err = os.Rename(tmpName, final); err != nil {
		return "", err
	}
	id := uuid.NewString()
	if _, err = p.DB.Exec("INSERT INTO artifacts VALUES(?,?,?,?,?)", id, s.ID, s.ChallengeID, s.Version, rel); err != nil {
		_ = os.Remove(final)
		return "", err
	}
	return id, nil
}
