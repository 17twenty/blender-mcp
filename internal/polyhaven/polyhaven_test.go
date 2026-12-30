package polyhaven

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fake struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
	uas  []string
}

func sum(b string) string { h := md5.Sum([]byte(b)); return hex.EncodeToString(h[:]) }

func newFake(t *testing.T) (*fake, *Client) {
	f := &fake{hits: map[string]int{}}
	files := map[string]string{"/dl/chair.gltf": "GLTF", "/dl/chair.bin": "BIN", "/dl/tex/wood.jpg": "JPEG"}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		f.uas = append(f.uas, r.UserAgent())
		f.mu.Unlock()
		base := "https://" + r.Host
		switch {
		case r.URL.Path == "/assets":
			json.NewEncoder(w).Encode(map[string]any{
				"wooden_chair":  map[string]any{"name": "Wooden Chair", "categories": []string{"furniture"}, "tags": []string{"wood", "seat"}, "download_count": 50},
				"office_chair":  map[string]any{"name": "Office Chair", "categories": []string{"furniture"}, "tags": []string{"seat"}, "download_count": 900},
				"wooden_barrel": map[string]any{"name": "Wooden Barrel", "categories": []string{"props"}, "tags": []string{"wood"}, "download_count": 10},
			})
		case r.URL.Path == "/files/wooden_chair":
			json.NewEncoder(w).Encode(map[string]any{"gltf": map[string]any{"2k": map[string]any{"gltf": map[string]any{
				"url": base + "/dl/chair.gltf", "size": 4, "md5": sum("GLTF"),
				"include": map[string]any{
					"chair.bin":    map[string]any{"url": base + "/dl/chair.bin", "size": 3, "md5": sum("BIN")},
					"tex/wood.jpg": map[string]any{"url": base + "/dl/tex/wood.jpg", "size": 4, "md5": sum("JPEG")},
				},
			}}}})
		case files[r.URL.Path] != "":
			w.Write([]byte(files[r.URL.Path]))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	c := &Client{API: f.srv.URL, UserAgent: "blender-mcp/test", Cache: t.TempDir(), HTTP: f.srv.Client(), Hosts: map[string]bool{"127.0.0.1": true}}
	return f, c
}

func TestSearch(t *testing.T) {
	_, c := newFake(t)
	for _, tc := range []struct {
		query, category string
		want            []string
	}{
		{"", "", []string{"office_chair", "wooden_chair", "wooden_barrel"}}, // most downloaded first
		{"chair", "", []string{"office_chair", "wooden_chair"}},
		{"wood seat", "", []string{"wooden_chair"}}, // every word must match
		{"wood", "props", []string{"wooden_barrel"}},
		{"spaceship", "", nil},
	} {
		got, total, err := c.Search(context.Background(), Model, tc.query, tc.category, 10)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, a := range got {
			ids = append(ids, a.ID)
		}
		if strings.Join(ids, ",") != strings.Join(tc.want, ",") || total != len(tc.want) {
			t.Errorf("%q/%q: got %v (total %d), want %v", tc.query, tc.category, ids, total, tc.want)
		}
	}
}

func TestDownload(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	files, err := c.Files(ctx, "wooden_chair")
	if err != nil {
		t.Fatal(err)
	}
	file, res, err := files.Pick("gltf", "4k", "gltf") // falls back to 2k
	if err != nil || res != "2k" {
		t.Fatalf("Pick = %v, %q, %v", file.URL, res, err)
	}
	path, err := c.Download(ctx, "wooden_chair", res, "chair.gltf", file, nil)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"chair.gltf": "GLTF", "chair.bin": "BIN", "tex/wood.jpg": "JPEG"} {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), rel))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v", rel, b, err)
		}
	}
	// Cached files with the right MD5 are not fetched again.
	if _, err := c.Download(ctx, "wooden_chair", res, "chair.gltf", file, nil); err != nil {
		t.Fatal(err)
	}
	if f.hits["/dl/chair.bin"] != 1 {
		t.Errorf("chair.bin fetched %d times, want 1 (cached)", f.hits["/dl/chair.bin"])
	}
	for _, ua := range f.uas {
		if ua != "blender-mcp/test" {
			t.Errorf("a request went out with User-Agent %q: the API terms require ours on every request", ua)
		}
	}
}

func TestDownloadRefuses(t *testing.T) {
	_, c := newFake(t)
	base := strings.Replace(c.API, "https://", "", 1)
	for _, tc := range []struct {
		name string
		file File
		main string
		want string
	}{
		{"an include escaping the cache", File{URL: "https://" + base + "/dl/chair.gltf", Include: map[string]File{"../../evil": {URL: "https://" + base + "/dl/chair.bin"}}}, "chair.gltf", "unsafe path"},
		{"an absolute include", File{URL: "https://" + base + "/dl/chair.gltf", Include: map[string]File{"/etc/passwd": {URL: "https://" + base + "/dl/chair.bin"}}}, "chair.gltf", "unsafe path"},
		{"another host", File{URL: "https://example.com/x.gltf"}, "x.gltf", "not a Poly Haven"},
		{"plain http", File{URL: "http://" + base + "/dl/chair.gltf"}, "x.gltf", "not a Poly Haven"},
		{"a bad checksum", File{URL: "https://" + base + "/dl/chair.gltf", Size: 4, MD5: sum("nope")}, "x.gltf", "MD5 mismatch"},
		{"a wrong size", File{URL: "https://" + base + "/dl/chair.gltf", Size: 99}, "x.gltf", "want 99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Download(context.Background(), "x", "1k", tc.main, tc.file, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
