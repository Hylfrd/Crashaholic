package runtime

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Leave room for the envelope and continuation keys below Norma's 30,000-byte cap.
const pageContentBytes = 28000

func pageNumber(a args, key string, fallback, minValue, maxValue int64) (int64, error) {
	raw, ok := a[key]
	if !ok {
		return fallback, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < minValue || v > maxValue {
		return 0, fmt.Errorf("invalid %s: expected %d..%d", key, minValue, maxValue)
	}
	return v, nil
}

func listPage(f *os.File, a args) (any, error) {
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	visible := names[:0]
	for _, name := range names {
		if validPath(name) {
			visible = append(visible, name)
		}
	}
	sort.Strings(visible)
	offset, err := pageNumber(a, "offset", 1, 1, int64(len(visible))+1)
	if err != nil {
		return nil, err
	}
	limit, err := pageNumber(a, "limit", 200, 1, 512)
	if err != nil {
		return nil, err
	}
	entries := []string{}
	remaining := pageContentBytes
	for _, name := range visible[offset-1:] {
		encoded, _ := json.Marshal(name)
		remaining -= len(encoded) + 1
		if remaining < 0 || int64(len(entries)) >= limit {
			break
		}
		entries = append(entries, name)
	}
	next := offset + int64(len(entries))
	more := next <= int64(len(visible))
	page := map[string]any{"entries": entries, "offset": offset, "truncated": more}
	if more {
		page["next_offset"] = next
	}
	return page, nil
}

// Find the absolute line and byte positions together. ReadSlice keeps the
// working set bounded even when a skipped line is several megabytes long.
func textPosition(f io.ReaderAt, size int64, a args) (int64, int64, error) {
	target, err := pageNumber(a, "offset", 1, 1, size+1)
	if err != nil {
		return 0, 0, err
	}
	n, err := pageNumber(a, "byte_offset", 0, 0, size)
	if err != nil {
		return 0, 0, err
	}
	var pos int64
	line := int64(1)
	end := size
	if n > 0 {
		end = n
	}
	r := bufio.NewReader(io.NewSectionReader(f, 0, end))
	for pos < n || line < target {
		part, err := r.ReadSlice('\n')
		pos += int64(len(part))
		switch err {
		case nil:
			line++
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if line < target {
				return 0, 0, errors.New("line offset beyond end of file")
			}
			return pos, line, nil
		default:
			return 0, 0, err
		}
	}
	return pos, line, nil
}

func readPage(f *os.File, a args, readMax int64) (any, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	return readContent(f, st.Size(), a, readMax)
}

func readContent(f io.ReaderAt, size int64, a args, readMax int64) (any, error) {
	if size < 0 || readMax <= 0 {
		return nil, errors.New("invalid size or byte limit")
	}
	format := a["format"]
	if a["offset"] != "" && (a["byte_offset"] != "" || format == "base64") {
		return nil, errors.New("use byte_offset without offset for byte reads")
	}
	if format == "base64" {
		start, err := pageNumber(a, "byte_offset", 0, 0, size)
		if err != nil {
			return nil, err
		}
		limit, err := pageNumber(a, "limit", 2000, 1, 2000)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.NewSectionReader(f, start, min(readMax, limit)))
		if err != nil {
			return nil, err
		}
		end := start + int64(len(data))
		page := map[string]any{"base64": base64.StdEncoding.EncodeToString(data), "byte_offset": start, "size": size, "truncated": end < size}
		if end < size {
			page["next_byte_offset"] = end
		}
		return page, nil
	}
	if format != "" && format != "auto" && format != "text" {
		return nil, errors.New("unknown format")
	}
	limit, err := pageNumber(a, "limit", 200, 1, 2000)
	if err != nil {
		return nil, err
	}
	start, line, err := textPosition(f, size, a)
	if err != nil {
		return nil, err
	}
	// Peek past the byte limit just enough to distinguish a split UTF-8 rune
	// from a genuinely invalid byte. Never return part of a rune.
	capBytes := min(readMax, pageContentBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, start, capBytes+utf8.UTFMax))
	if err != nil {
		return nil, err
	}
	if a["byte_offset"] != "" && len(data) > 0 && !utf8.RuneStart(data[0]) && format == "text" {
		return nil, errors.New("byte_offset must be a UTF-8 boundary")
	}
	var text strings.Builder
	budget := pageContentBytes
	pos := 0
	current := line
	for pos < len(data) && int64(pos) < capBytes && current-line < limit {
		if budget < 6 {
			break
		}
		c, n := utf8.DecodeRune(data[pos:])
		if (c == utf8.RuneError && n == 1) || c == 0 {
			if format == "text" {
				return nil, errors.New("not UTF-8 text; use format=base64")
			}
			preview := data[:min(len(data), 32, int(capBytes))]
			return map[string]any{"format": "binary", "size": size, "byte_offset": start, "preview_hex": hex.EncodeToString(preview), "truncated": start+int64(len(preview)) < size, "hint": "use format=base64 and byte_offset for exact bytes"}, nil
		}
		if int64(pos+n) > capBytes {
			if pos == 0 {
				return nil, errors.New("read_bytes too small for one UTF-8 character")
			}
			break
		}
		if pos == 0 || data[pos-1] == '\n' {
			prefix := "L" + strconv.FormatInt(current, 10) + ": "
			if budget < len(prefix)+6 {
				break
			}
			text.WriteString(prefix)
			budget -= len(prefix)
		}
		text.Write(data[pos : pos+n])
		pos += n
		// encoding/json escapes controls, HTML delimiters and these separators.
		if c < 32 || strings.ContainsRune("\\\"&<>\u2028\u2029", c) {
			budget -= 6
		} else {
			budget -= n
		}
		if c == '\n' {
			current++
		}
	}
	end := start + int64(pos)
	page := map[string]any{"text": text.String(), "offset": line, "byte_offset": start, "truncated": end < size}
	if end < size {
		page["next_byte_offset"] = end
		if pos > 0 && data[pos-1] == '\n' {
			page["next_offset"] = current
		}
	}
	return page, nil
}
