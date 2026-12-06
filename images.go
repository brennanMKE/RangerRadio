package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Station pictures and banners come from the provider that offers them
// (radio.Station.Image, radio.Info.Banner). The page cannot load them
// straight from the provider: macOS's web view refuses plain-HTTP
// subresources from an app page. So the page asks for
// /provider/<provider key>/<path> and this fetches it from the provider and
// keeps a copy. The paths carry a version, so a cached copy never goes stale.

const providerImagePrefix = "/provider/"

type imageCache struct {
	mu    sync.Mutex
	items map[string]cachedImage
}

type cachedImage struct {
	body []byte
	typ  string
}

const maxCachedImages = 128

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, providerImagePrefix)
	if !ok || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	escKey, path, ok := strings.Cut(rest, "/")
	key, err := url.PathUnescape(escKey)
	if !ok || err != nil || !strings.HasPrefix("/"+path, "/api/images/") {
		http.NotFound(w, r)
		return
	}
	a.mu.Lock()
	p := a.providers[key]
	base := ""
	if p != nil {
		base = p.base
	}
	a.mu.Unlock()
	if base == "" {
		http.NotFound(w, r)
		return
	}
	src := base + "/" + path
	if r.URL.RawQuery != "" {
		src += "?" + r.URL.RawQuery
	}

	a.images.mu.Lock()
	img, hit := a.images.items[src]
	a.images.mu.Unlock()
	if !hit {
		var err error
		if img, err = fetchImage(r.Context(), src); err != nil {
			// The page falls back to the app's own copy, then a letter.
			log.Printf("picture %s from %s: %v", path, key, err)
			http.NotFound(w, r)
			return
		}
		a.images.mu.Lock()
		if a.images.items == nil || len(a.images.items) >= maxCachedImages {
			a.images.items = map[string]cachedImage{}
		}
		a.images.items[src] = img
		a.images.mu.Unlock()
	}
	w.Header().Set("Content-Type", img.typ)
	w.Header().Set("Cache-Control", "max-age=604800")
	w.Write(img.body)
}

func fetchImage(ctx context.Context, src string) (cachedImage, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	resp, err := cmdClient.Do(req)
	if err != nil {
		return cachedImage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cachedImage{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return cachedImage{}, err
	}
	typ := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(typ, "image/") {
		typ = http.DetectContentType(body)
		if !strings.HasPrefix(typ, "image/") {
			return cachedImage{}, fmt.Errorf("not an image (%s)", typ)
		}
	}
	return cachedImage{body: body, typ: typ}, nil
}
