package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// SupplementInput adds material without changing an immutable platform
// snapshot. Files point at already staged project files (normally an upload
// batch). The project hard-links them into an immutable local layer.
type SupplementInput struct {
	Description string
	Hints       []string
	Files       []FileRef
}

type supplementFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Image  bool   `json:"image,omitempty"`
}

type supplementLayer struct {
	ID          string           `json:"id"`
	Description string           `json:"description,omitempty"`
	Hints       []string         `json:"hints,omitempty"`
	Files       []supplementFile `json:"files,omitempty"`
}

func isPlatformInput(in Input) bool {
	return in.Source != "" && in.Source != "manual"
}

func (p *Project) supplementRoot(c Challenge) string {
	return filepath.Join(c.Dir, "supplements")
}

func (p *Project) supplementFile(c Challenge, layerID, name string) string {
	return filepath.Join(p.supplementRoot(c), "blobs", layerID, name)
}

func loadSupplementLayers(c Challenge) ([]supplementLayer, error) {
	path := filepath.Join(c.Dir, "supplements", "layers.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var layers []supplementLayer
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&layers); err != nil {
		return nil, errors.New("local supplement index is invalid")
	}
	seenLayers := map[string]bool{}
	for _, layer := range layers {
		if _, err := uuid.Parse(layer.ID); err != nil || seenLayers[layer.ID] {
			return nil, errors.New("local supplement index has invalid layer id")
		}
		seenLayers[layer.ID] = true
		seenFiles := map[string]bool{}
		for _, f := range layer.Files {
			key := strings.ToLower(f.Name)
			if !validLeaf(f.Name) || seenFiles[key] || f.Size < 0 || len(f.SHA256) != 64 {
				return nil, errors.New("local supplement index has invalid file metadata")
			}
			seenFiles[key] = true
		}
	}
	return layers, nil
}

func saveSupplementLayers(c Challenge, layers []supplementLayer) error {
	dir := filepath.Join(c.Dir, "supplements")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(layers, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".layers-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "layers.json"))
}

func localSupplementName(id, name string) string {
	prefix := "local--" + id[:8] + "--"
	if len(prefix)+len(name) <= 240 {
		return prefix + name
	}
	ext := filepath.Ext(name)
	if len(ext) > 24 {
		ext = ""
	}
	left := 240 - len(prefix) - len(ext)
	if left < 1 {
		left = 1
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if len(base) > left {
		base = base[:left]
	}
	for len(base) > 0 && !utf8.ValidString(base) {
		base = base[:len(base)-1]
	}
	return prefix + base + ext
}

func appendSupplementLayer(c Challenge, in *Input, layer supplementLayer) error {
	if text := strings.TrimSpace(layer.Description); text != "" && !strings.HasSuffix(in.Description, "\n\n"+text) {
		if in.Description != "" {
			in.Description += "\n\n"
		}
		in.Description += text
	}
	for _, hint := range layer.Hints {
		if strings.TrimSpace(hint) != "" && !slices.Contains(in.Hints, hint) {
			in.Hints = append(in.Hints, hint)
		}
	}
	used := map[string]bool{}
	for _, f := range in.Files {
		used[strings.ToLower(f.Name)] = true
	}
	for name := range in.Attachments {
		used[strings.ToLower(name)] = true
	}
	for name := range in.Images {
		used[strings.ToLower(name)] = true
	}
	for _, f := range layer.Files {
		name := f.Name
		if used[strings.ToLower(name)] {
			name = localSupplementName(layer.ID, f.Name)
			for i := 2; used[strings.ToLower(name)]; i++ {
				name = localSupplementName(layer.ID, fmt.Sprintf("%d-%s", i, f.Name))
			}
		}
		used[strings.ToLower(name)] = true
		in.Files = append(in.Files, FileRef{
			Name: name, Size: f.Size, SHA256: f.SHA256, Image: f.Image,
			Path: filepath.Join(c.Dir, "supplements", "blobs", layer.ID, f.Name),
		})
		in.Provenance = append(in.Provenance, MaterialSource{
			Layer: "local_supplement", Name: name, OriginalName: f.Name,
			SupplementID: layer.ID, Size: f.Size, SHA256: f.SHA256, Image: f.Image,
		})
	}
	return nil
}

// applyStoredSupplements overlays every local layer onto a fresh platform
// snapshot. It is called only when a platform refresh replaces the base.
func (p *Project) applyStoredSupplements(c Challenge, in *Input) error {
	layers, err := loadSupplementLayers(c)
	if err != nil {
		return err
	}
	for _, layer := range layers {
		if err := appendSupplementLayer(c, in, layer); err != nil {
			return err
		}
	}
	in.SupplementsApplied = true
	return nil
}

// AddSupplement stores one immutable local layer and returns the current
// snapshot input with that new layer appended. The caller publishes it through
// Import with SupplementsApplied=true.
func (p *Project) AddSupplement(id string, in SupplementInput) (Input, Challenge, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, _, err := p.readChallenge(p.DB.QueryRow(challengeSelect+" WHERE id=?", id))
	if err != nil {
		return Input{}, c, err
	}
	if !isPlatformInput(Input{Source: c.Source}) {
		return Input{}, c, errors.New("local supplement layers are only for platform-backed challenges")
	}
	if strings.TrimSpace(in.Description) == "" && len(in.Hints) == 0 && len(in.Files) == 0 {
		return Input{}, c, errors.New("empty supplement")
	}
	layerID := uuid.NewString()
	dir := filepath.Join(p.supplementRoot(c), "blobs", layerID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Input{}, c, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(dir)
		}
	}()
	layer := supplementLayer{ID: layerID, Description: in.Description, Hints: append([]string(nil), in.Hints...)}
	seen := map[string]bool{}
	for _, file := range in.Files {
		if !validLeaf(file.Name) || seen[strings.ToLower(file.Name)] {
			return Input{}, c, errors.New("invalid or duplicate supplement filename")
		}
		seen[strings.ToLower(file.Name)] = true
		st, err := os.Lstat(file.Path)
		if err != nil || !st.Mode().IsRegular() {
			return Input{}, c, fmt.Errorf("supplement file %q is unavailable", file.Name)
		}
		if file.Size != 0 && file.Size != st.Size() {
			return Input{}, c, fmt.Errorf("supplement file %q changed before import", file.Name)
		}
		sum := file.SHA256
		if sum == "" {
			sum, err = fileSHA256(file.Path)
			if err != nil {
				return Input{}, c, err
			}
		}
		if len(sum) != 64 {
			return Input{}, c, fmt.Errorf("supplement file %q has invalid digest", file.Name)
		}
		target := filepath.Join(dir, file.Name)
		if err := copyOrLink(p.Dir, file.Path, target); err != nil {
			return Input{}, c, err
		}
		layer.Files = append(layer.Files, supplementFile{Name: file.Name, Size: st.Size(), SHA256: strings.ToLower(sum), Image: file.Image})
	}
	layers, err := loadSupplementLayers(c)
	if err != nil {
		return Input{}, c, err
	}
	layers = append(layers, layer)
	if err = saveSupplementLayers(c, layers); err != nil {
		return Input{}, c, err
	}
	current, err := p.Input(id)
	if err != nil {
		return Input{}, c, err
	}
	if err = appendSupplementLayer(c, &current, layer); err != nil {
		return Input{}, c, err
	}
	current.SupplementsApplied = true
	ok = true
	return current, c, nil
}
