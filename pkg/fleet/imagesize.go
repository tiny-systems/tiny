package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Media types a registry answers a manifest request with.
const (
	mediaOCIIndex     = "application/vnd.oci.image.index.v1+json"
	mediaDockerList   = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaOCIManifest  = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerManif  = "application/vnd.docker.distribution.manifest.v2+json"
	manifestAccept    = mediaOCIIndex + "," + mediaDockerList + "," + mediaOCIManifest + "," + mediaDockerManif
	maxManifest       = 4 << 20
	imageSizeDeadline = 10 * time.Second
)

var (
	sizeMu    sync.Mutex
	sizeCache = map[string]int64{}
)

// ImageSize is how much a machine downloads for an image on the given
// architecture (amd64, arm64): the sum of its compressed layers, as its
// registry lists them. Public images only; the answer is kept for the
// life of the process.
func ImageSize(ctx context.Context, image, arch string) (int64, error) {
	key := image + "|" + arch
	sizeMu.Lock()
	n, ok := sizeCache[key]
	sizeMu.Unlock()
	if ok {
		return n, nil
	}
	ctx, cancel := context.WithTimeout(ctx, imageSizeDeadline)
	defer cancel()
	n, err := fetchImageSize(ctx, http.DefaultClient, image, arch)
	if err != nil {
		return 0, err
	}
	sizeMu.Lock()
	sizeCache[key] = n
	sizeMu.Unlock()
	return n, nil
}

// imageRef splits an image into the registry's host, the repository and
// the tag or digest. Docker Hub names get their full form.
func imageRef(image string) (host, repo, ref string) {
	full := fullImageName(image)
	host, rest, _ := strings.Cut(full, "/")
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	repo, ref = rest, "latest"
	if r, d, ok := strings.Cut(rest, "@"); ok {
		repo, ref = r, d
	} else if i := strings.LastIndex(rest, ":"); i > strings.LastIndex(rest, "/") {
		repo, ref = rest[:i], rest[i+1:]
	}
	return host, repo, ref
}

func fetchImageSize(ctx context.Context, hc *http.Client, image, arch string) (int64, error) {
	host, repo, ref := imageRef(image)
	reg := &registry{hc: hc, base: "https://" + host, repo: repo}
	return reg.size(ctx, ref, arch)
}

type registry struct {
	hc    *http.Client
	base  string // https://ghcr.io
	repo  string
	token string
}

type manifest struct {
	MediaType string `json:"mediaType"`
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
	Config struct {
		Size int64 `json:"size"`
	} `json:"config"`
	Layers []struct {
		Size int64 `json:"size"`
	} `json:"layers"`
}

func (r *registry) size(ctx context.Context, ref, arch string) (int64, error) {
	m, err := r.manifest(ctx, ref)
	if err != nil {
		return 0, err
	}
	if len(m.Manifests) > 0 {
		digest := ""
		for _, p := range m.Manifests {
			if p.Platform.OS == "linux" && p.Platform.Architecture == arch {
				digest = p.Digest
				break
			}
		}
		if digest == "" {
			return 0, fmt.Errorf("no linux/%s image", arch)
		}
		if m, err = r.manifest(ctx, digest); err != nil {
			return 0, err
		}
	}
	if len(m.Layers) == 0 {
		return 0, errors.New("the manifest lists no layers")
	}
	total := m.Config.Size
	for _, l := range m.Layers {
		total += l.Size
	}
	return total, nil
}

// manifest fetches one manifest, getting an anonymous pull token first
// when the registry asks for one.
func (r *registry) manifest(ctx context.Context, ref string) (*manifest, error) {
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/v2/"+r.repo+"/manifests/"+ref, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", manifestAccept)
		if r.token != "" {
			req.Header.Set("Authorization", "Bearer "+r.token)
		}
		resp, err := r.hc.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest))
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized && r.token == "":
			if err := r.login(ctx, resp.Header.Get("WWW-Authenticate")); err != nil {
				return nil, err
			}
			continue
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("registry answered %s", resp.Status)
		}
		m := &manifest{}
		if err := json.Unmarshal(body, m); err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, errors.New("the registry wants a sign-in")
}

// login gets an anonymous token from the realm a 401 names:
// Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:x:pull".
func (r *registry) login(ctx context.Context, challenge string) error {
	params := map[string]string{}
	rest, ok := strings.CutPrefix(challenge, "Bearer ")
	if !ok {
		return errors.New("the registry wants a sign-in tiny can't do")
	}
	for part := range strings.SplitSeq(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		params[k] = strings.Trim(v, `"`)
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" {
		return errors.New("the registry names no usable sign-in address")
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + r.repo + ":pull"
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return err
	}
	if r.token = tok.Token; r.token == "" {
		r.token = tok.AccessToken
	}
	if r.token == "" {
		return errors.New("the registry gave no token")
	}
	return nil
}

// HumanSize says a byte count the way a person reads it: 612 MB, 1.2 GB.
func HumanSize(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	default:
		return fmt.Sprintf("%.0f KB", float64(n)/1e3)
	}
}
