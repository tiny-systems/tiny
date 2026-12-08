package runtimeinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"runtime/debug"
	"strings"
	"sync"

	"golang.org/x/mod/semver"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/tiny-systems/tiny/config"
	"github.com/tiny-systems/tiny/internal/kube"
)

// The stamp Apply leaves on the namespace once everything is applied: which
// manifests went in and which tiny release carried them. MissingFields only
// sees CRD fields; the stamp also catches a changed policy or role.
const (
	StampHashKey    = "agents.tinysystems.io/runtime-hash"
	StampVersionKey = "agents.tinysystems.io/runtime-version"
	modulePath      = "github.com/tiny-systems/tiny"
)

// Stamp is what a namespace says about the runtime installed in it.
type Stamp struct {
	Hash    string
	Version string
}

var (
	hashOnce sync.Once
	hash     string
	version  string
)

// SetVersion records the CLI's release version (its ldflags stamp) for
// binaries whose build info doesn't carry one.
func SetVersion(v string) {
	if v != "dev" {
		version = v
	}
}

// Version is the tiny release this binary's manifests come from, or ""
// for a development build. A program importing this module reads it from
// its own build info; the CLI sets it with SetVersion.
func Version() string {
	if version != "" {
		return version
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	if bi.Main.Path == modulePath {
		return release(bi.Main.Version)
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			if d.Replace != nil {
				return ""
			}
			return release(d.Version)
		}
	}
	return ""
}

func release(v string) string {
	if semver.IsValid(v) && semver.Prerelease(v) == "" {
		return v
	}
	return ""
}

// ManifestHash identifies the embedded manifests: any change to a CRD,
// policy or role changes it.
func ManifestHash() string {
	hashOnce.Do(func() {
		h := sha256.New()
		_ = fs.WalkDir(config.Manifests, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := config.Manifests.ReadFile(path)
			if err != nil {
				return err
			}
			h.Write([]byte(path))
			h.Write(raw)
			return nil
		})
		hash = hex.EncodeToString(h.Sum(nil))[:16]
	})
	return hash
}

func stampAnnotations(v string) map[string]string {
	return map[string]string{StampHashKey: ManifestHash(), StampVersionKey: v}
}

// ReadStamp reads the namespace's stamp. ok is false when the namespace
// can't be read: unknown, not outdated.
func ReadStamp(ctx context.Context, k *kube.Client) (Stamp, bool) {
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	if err := k.Client.Get(ctx, types.NamespacedName{Name: k.Namespace}, ns); err != nil {
		return Stamp{}, false
	}
	a := ns.GetAnnotations()
	return Stamp{Hash: a[StampHashKey], Version: a[StampVersionKey]}, true
}

// Outdated reports whether this binary carries a newer runtime than the
// namespace has. It never says yes to a downgrade: a runtime stamped by a
// newer release stays put.
func Outdated(s Stamp) bool { return outdated(s, Version()) }

func outdated(s Stamp, self string) bool {
	if s.Hash == ManifestHash() {
		return false
	}
	have, want := canon(s.Version), canon(self)
	if have != "" && want != "" {
		return semver.Compare(have, want) < 0
	}
	return true
}

func canon(v string) string {
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !semver.IsValid(v) {
		return ""
	}
	return v
}
