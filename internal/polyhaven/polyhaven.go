// Package polyhaven is a small client for Poly Haven's public API
// (https://polyhaven.com/our-api): CC0 HDRIs, textures and models.
//
// The API's terms ask three things of a client, and this one does them:
// every request carries a User-Agent naming the software; products built
// on the live API show a "Powered by Poly Haven" credit (Credit, which the
// tools put in every result); and no bulk downloading, so nothing here
// fetches more than the one asset a caller asked for.
package polyhaven

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Credit is the attribution the API terms require.
const Credit = "Powered by Poly Haven (polyhaven.com), CC0"

// Kind is an asset type.
type Kind string

const (
	HDRI    Kind = "hdris"
	Texture Kind = "textures"
	Model   Kind = "models"
)

// ParseKind accepts the API's names and the singulars.
func ParseKind(s string) (Kind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "hdri", "hdris":
		return HDRI, nil
	case "texture", "textures":
		return Texture, nil
	case "model", "models":
		return Model, nil
	}
	return "", fmt.Errorf("type %q: want hdri, texture or model", s)
}

// Asset is one catalogue entry.
type Asset struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Kind       Kind     `json:"type"`
	Categories []string `json:"categories"`
	Tags       []string `json:"tags"`
	Downloads  int      `json:"downloads"`
	Authors    []string `json:"authors"`
	URL        string   `json:"url"`
}

// File is one downloadable file.
type File struct {
	URL     string          `json:"url"`
	Size    int64           `json:"size"`
	MD5     string          `json:"md5"`
	Include map[string]File `json:"include,omitempty"`
}

// Client talks to the API.
type Client struct {
	API       string // default https://api.polyhaven.com
	UserAgent string
	Cache     string // download directory
	HTTP      *http.Client
	// Hosts files may come from. The API hands out URLs; following one to
	// anywhere else would turn this into a downloader for arbitrary URLs.
	Hosts map[string]bool

	mu   sync.Mutex
	list map[Kind]listCache
}

type listCache struct {
	at     time.Time
	assets []Asset
}

// New returns a client for the live API.
func New(version string) (*Client, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return &Client{
		API:       "https://api.polyhaven.com",
		UserAgent: "blender-mcp/" + version + " (https://github.com/17twenty/blender-mcp; MCP server for Blender)",
		Cache:     filepath.Join(dir, "blender-mcp", "polyhaven"),
		HTTP:      &http.Client{Timeout: 5 * time.Minute},
		Hosts:     map[string]bool{"dl.polyhaven.org": true, "api.polyhaven.com": true, "cdn.polyhaven.com": true},
	}, nil
}

func (c *Client) get(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("poly haven: GET %s: %s", u, resp.Status)
	}
	return resp, nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	resp, err := c.get(ctx, c.API+path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

// Search lists assets of a kind whose id, name, tags or categories contain
// every word of query, most downloaded first.
func (c *Client) Search(ctx context.Context, kind Kind, query, category string, limit int) ([]Asset, int, error) {
	all, err := c.assets(ctx, kind)
	if err != nil {
		return nil, 0, err
	}
	words := strings.Fields(strings.ToLower(query))
	category = strings.ToLower(category)
	var hits []Asset
	for _, a := range all {
		hay := strings.ToLower(a.ID + " " + a.Name + " " + strings.Join(a.Tags, " ") + " " + strings.Join(a.Categories, " "))
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok && category != "" {
			ok = false
			for _, cat := range a.Categories {
				if strings.ToLower(cat) == category {
					ok = true
				}
			}
		}
		if ok {
			hits = append(hits, a)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Downloads > hits[j].Downloads })
	total := len(hits)
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, total, nil
}

// assets is the catalogue for a kind, cached for an hour: it is a few
// hundred KB and changes when an asset is published, not per request.
func (c *Client) assets(ctx context.Context, kind Kind) ([]Asset, error) {
	c.mu.Lock()
	if lc, ok := c.list[kind]; ok && time.Since(lc.at) < time.Hour {
		c.mu.Unlock()
		return lc.assets, nil
	}
	c.mu.Unlock()
	var raw map[string]struct {
		Name       string         `json:"name"`
		Categories []string       `json:"categories"`
		Tags       []string       `json:"tags"`
		Downloads  int            `json:"download_count"`
		Authors    map[string]any `json:"authors"`
	}
	if err := c.getJSON(ctx, "/assets?t="+url.QueryEscape(string(kind)), &raw); err != nil {
		return nil, err
	}
	out := make([]Asset, 0, len(raw))
	for id, a := range raw {
		authors := make([]string, 0, len(a.Authors))
		for name := range a.Authors {
			authors = append(authors, name)
		}
		sort.Strings(authors)
		out = append(out, Asset{ID: id, Name: a.Name, Kind: kind, Categories: a.Categories, Tags: a.Tags, Downloads: a.Downloads, Authors: authors, URL: "https://polyhaven.com/a/" + id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	c.mu.Lock()
	if c.list == nil {
		c.list = map[Kind]listCache{}
	}
	c.list[kind] = listCache{time.Now(), out}
	c.mu.Unlock()
	return out, nil
}

// Info is one asset's catalogue entry, by id.
func (c *Client) Info(ctx context.Context, id string) (Asset, error) {
	var raw struct {
		Name       string         `json:"name"`
		Type       int            `json:"type"`
		Categories []string       `json:"categories"`
		Tags       []string       `json:"tags"`
		Downloads  int            `json:"download_count"`
		Authors    map[string]any `json:"authors"`
	}
	if err := c.getJSON(ctx, "/info/"+url.PathEscape(id), &raw); err != nil {
		return Asset{}, err
	}
	kind := map[int]Kind{0: HDRI, 1: Texture, 2: Model}[raw.Type]
	if kind == "" {
		return Asset{}, fmt.Errorf("poly haven: %s has unknown type %d", id, raw.Type)
	}
	authors := make([]string, 0, len(raw.Authors))
	for name := range raw.Authors {
		authors = append(authors, name)
	}
	sort.Strings(authors)
	return Asset{ID: id, Name: raw.Name, Kind: kind, Categories: raw.Categories, Tags: raw.Tags, Downloads: raw.Downloads, Authors: authors, URL: "https://polyhaven.com/a/" + id}, nil
}

// Files is the raw /files tree: map type → resolution → format → File for
// texture maps and HDRIs; "gltf"/"blend" → resolution → format → File.
type Files map[string]map[string]map[string]File

// Files fetches an asset's file tree.
func (c *Client) Files(ctx context.Context, id string) (Files, error) {
	var raw map[string]json.RawMessage
	if err := c.getJSON(ctx, "/files/"+url.PathEscape(id), &raw); err != nil {
		return nil, err
	}
	out := Files{}
	for k, v := range raw {
		var tree map[string]map[string]File
		if json.Unmarshal(v, &tree) == nil {
			out[k] = tree
		}
	}
	return out, nil
}

// Pick returns files[kind][res][format], falling back to the nearest
// available resolution at or below res, then any above it.
func (f Files) Pick(kind, res, format string) (File, string, error) {
	byRes, ok := f[kind]
	if !ok {
		return File{}, "", fmt.Errorf("no %s files", kind)
	}
	order := []string{"1k", "2k", "4k", "8k", "16k"}
	idx := -1
	for i, r := range order {
		if r == res {
			idx = i
		}
	}
	if idx < 0 {
		return File{}, "", fmt.Errorf("resolution %q: want 1k, 2k, 4k or 8k", res)
	}
	try := []string{}
	for i := idx; i >= 0; i-- {
		try = append(try, order[i])
	}
	for i := idx + 1; i < len(order); i++ {
		try = append(try, order[i])
	}
	for _, r := range try {
		if file, ok := byRes[r][format]; ok {
			return file, r, nil
		}
	}
	return File{}, "", fmt.Errorf("no %s %s file at any resolution", kind, format)
}

// Download fetches f (and everything it includes) into the cache under
// id/res, verifying each file's MD5, and returns the main file's path.
// Files already cached with the right MD5 are not fetched again.
func (c *Client) Download(ctx context.Context, id, res, name string, f File, progress func(done, total int, file string)) (string, error) {
	dir := filepath.Join(c.Cache, safeName(id), safeName(res))
	files := map[string]File{name: f}
	for rel, inc := range f.Include {
		files[rel] = inc
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for i, rel := range names {
		dst, err := within(dir, rel)
		if err != nil {
			return "", err
		}
		if err := c.fetch(ctx, files[rel], dst); err != nil {
			return "", fmt.Errorf("%s: %w", rel, err)
		}
		if progress != nil {
			progress(i+1, len(names), rel)
		}
	}
	return filepath.Join(dir, name), nil
}

func (c *Client) fetch(ctx context.Context, f File, dst string) error {
	if f.MD5 != "" {
		if sum, err := fileMD5(dst); err == nil && sum == f.MD5 {
			return nil
		}
	}
	u, err := url.Parse(f.URL)
	if err != nil || u.Scheme != "https" || !c.Hosts[u.Hostname()] {
		return fmt.Errorf("refusing to download %q: not a Poly Haven https URL", f.URL)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	resp, err := c.get(ctx, f.URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".part-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := md5.New()
	limit := f.Size + 1<<20
	if f.Size <= 0 {
		limit = 2 << 30
	}
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, limit))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if f.Size > 0 && n != f.Size {
		return fmt.Errorf("got %d bytes, want %d", n, f.Size)
	}
	if f.MD5 != "" && hex.EncodeToString(h.Sum(nil)) != f.MD5 {
		return errors.New("MD5 mismatch")
	}
	return os.Rename(tmp.Name(), dst)
}

// within joins rel under dir and refuses anything that escapes it: the
// include map's keys come from the network and become file paths.
func within(dir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, `\`) {
		return "", fmt.Errorf("unsafe path %q", rel)
	}
	p := filepath.Join(dir, filepath.FromSlash(rel))
	r, err := filepath.Rel(dir, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe path %q", rel)
	}
	return p, nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func fileMD5(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
