package project

import (
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gmtext "github.com/yuin/goldmark/text"
)

var writeupParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.TaskList, extension.Strikethrough)).Parser()

func writeupScreenshotPath(dest string) bool {
	if dest == "" || strings.ContainsAny(dest, "\r\n\x00\\") || strings.HasPrefix(dest, "/") || strings.Contains(dest, "://") {
		return false
	}
	clean := path.Clean(dest)
	if clean != dest || path.Dir(clean) != "screenshots" || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return false
	}
	switch strings.ToLower(path.Ext(clean)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return len(clean) > len("screenshots/")+len(path.Ext(clean))
	default:
		return false
	}
}

func writeupScreenshotDestinations(source string) []string {
	doc := writeupParser.Parse(gmtext.NewReader([]byte(source)))
	seen := map[string]bool{}
	var out []string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if image, ok := n.(*ast.Image); ok {
			dest := string(image.Destination)
			if writeupScreenshotPath(dest) && !seen[dest] {
				seen[dest] = true
				out = append(out, dest)
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}

func rewriteWriteupDestinations(source string, renamed map[string]string) string {
	if len(renamed) == 0 {
		return source
	}
	var out strings.Builder
	out.Grow(len(source) + len(renamed)*16)
	last := 0
	for i := 0; i < len(source); {
		rel := strings.Index(source[i:], "](")
		if rel < 0 {
			break
		}
		at := i + rel
		start := at + 2
		closeRel := strings.IndexByte(source[start:], ')')
		if closeRel < 0 {
			break
		}
		inner := source[start : start+closeRel]
		destEnd := strings.IndexAny(inner, " \t")
		if destEnd < 0 {
			destEnd = len(inner)
		}
		dest := inner[:destEnd]
		if replacement, ok := renamed[dest]; ok {
			out.WriteString(source[last:start])
			out.WriteString(replacement)
			last = start + destEnd
			i = last
			continue
		}
		i = start + closeRel
	}
	if last == 0 {
		return source
	}
	out.WriteString(source[last:])
	return out.String()
}

// copyWriteupScreenshots makes referenced tool screenshots part of the
// published writeup. The Markdown the model produces names files relative to
// its WorkDir; the published report lives elsewhere and needs stable copies.
// The copy manifest is returned so the archive builder does not rescan paths.
func copyWriteupScreenshots(c Challenge, s Session, text, publication string) (string, []string, error) {
	destinations := writeupScreenshotDestinations(text)
	if len(destinations) == 0 {
		return text, nil, nil
	}
	src, err := os.OpenRoot(s.WorkDir)
	if err != nil {
		return "", nil, err
	}
	defer src.Close()
	shotDir, err := src.Lstat("screenshots")
	if err != nil {
		return "", nil, errors.New("writeup references a screenshot before any screenshot exists")
	}
	if !shotDir.IsDir() || shotDir.Mode()&os.ModeSymlink != 0 {
		return "", nil, errors.New("invalid writeup screenshots directory")
	}
	assets := filepath.Join(c.Dir, "writeup-assets")
	if err = os.Mkdir(assets, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", nil, err
	}
	if err = realDir(assets); err != nil {
		return "", nil, err
	}
	dir := filepath.Join(assets, publication)
	if err = os.Mkdir(dir, 0700); err != nil {
		return "", nil, err
	}
	renamed := make(map[string]string, len(destinations))
	manifest := make([]string, 0, len(destinations))
	for _, rel := range destinations {
		info, statErr := src.Lstat(rel)
		if statErr != nil {
			return "", nil, statErr
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 8<<20 {
			return "", nil, errors.New("writeup screenshot must be a non-empty regular image up to 8 MiB")
		}
		in, openErr := src.Open(rel)
		if openErr != nil {
			return "", nil, openErr
		}
		name := filepath.Base(rel)
		out, createErr := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if createErr != nil {
			_ = in.Close()
			return "", nil, createErr
		}
		_, copyErr := io.Copy(out, in)
		closeErr := errors.Join(in.Close(), out.Close())
		if err = errors.Join(copyErr, closeErr); err != nil {
			return "", nil, err
		}
		destRel := path.Join("writeup-assets", publication, name)
		renamed[rel] = destRel
		manifest = append(manifest, destRel)
	}
	return rewriteWriteupDestinations(text, renamed), manifest, nil
}
