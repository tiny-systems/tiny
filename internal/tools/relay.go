package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

/* The relay: tiny-notify in the agent container holds no token, and calls
   the API server through the sidecar instead, on the same paths under
   /kube. The sidecar holds the helper's token and answers only for this
   helper's owner: it reads Sessions of the same owner, writes this
   Session's status, and scales this helper's Deployment. Everything else
   is refused. RBAC can't filter reads by owner; this can. */

const (
	relayPrefix     = "/kube"
	relaySessions   = "/apis/agents.tinysystems.io/v1alpha1/namespaces/"
	relayDeployment = "/apis/apps/v1/namespaces/"
	relayBodyMax    = 1 << 20
)

// relay serves the API calls tiny-notify makes, for this helper only.
func (s *Server) relay() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, relayPrefix)
		// Only in a helper's own pod (sidecar mode, its name from the
		// pod spec), and only for that pod: a standalone serve has
		// someone's credentials and knows callers by address alone.
		me := os.Getenv("TINY_SESSION_NAME")
		if me == "" || !loopback(r) || strings.Contains(path, "/.") || strings.Contains(path, "//") {
			relayRefuse(w, "this helper can't do that")
			return
		}
		switch {
		case strings.HasPrefix(path, relaySessions):
			s.relaySession(w, r, me, strings.Split(strings.TrimPrefix(path, relaySessions), "/"))
		case strings.HasPrefix(path, relayDeployment):
			s.relayScale(w, r, me, strings.Split(strings.TrimPrefix(path, relayDeployment), "/"))
		default:
			relayRefuse(w, "this helper can't do that")
		}
	})
}

// loopback reports whether the call comes from this pod itself.
func loopback(r *http.Request) bool {
	ip := net.ParseIP(remoteIP(r))
	return ip != nil && ip.IsLoopback()
}

// relaySession: <ns>/sessions, <ns>/sessions/<name>, <ns>/sessions/<me>/status.
func (s *Server) relaySession(w http.ResponseWriter, r *http.Request, me string, parts []string) {
	if len(parts) < 2 || parts[0] != s.Namespace || parts[1] != "sessions" {
		relayRefuse(w, "this helper can't do that")
		return
	}
	ctx := r.Context()
	self, err := s.self(ctx)
	if err != nil {
		relayError(w, err)
		return
	}
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		list := &agentsv1.SessionList{}
		if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
			relayError(w, err)
			return
		}
		kept := list.Items[:0]
		for _, it := range list.Items {
			if it.Spec.Owner == self.Spec.Owner {
				kept = append(kept, it)
			}
		}
		list.Items = kept
		writeJSON(w, list)
	case len(parts) == 3 && r.Method == http.MethodGet:
		se := &agentsv1.Session{}
		if err := s.Client.Get(ctx, s.key(parts[2]), se); err != nil {
			relayError(w, err)
			return
		}
		if se.Spec.Owner != self.Spec.Owner {
			relayRefuse(w, parts[2]+" belongs to someone else")
			return
		}
		writeJSON(w, se)
	case len(parts) == 4 && parts[2] == me && parts[3] == "status" && r.Method == http.MethodPatch:
		body, ok := relayBody(w, r)
		if !ok {
			return
		}
		if err := s.Client.Status().Patch(ctx, self, client.RawPatch(types.MergePatchType, body)); err != nil {
			relayError(w, err)
			return
		}
		writeJSON(w, self)
	default:
		relayRefuse(w, "this helper can't do that")
	}
}

// relayScale: <ns>/deployments/<me>-agent/scale, replicas only (idle
// sleep, and a run that is over).
func (s *Server) relayScale(w http.ResponseWriter, r *http.Request, me string, parts []string) {
	if len(parts) != 4 || parts[0] != s.Namespace || parts[1] != "deployments" ||
		parts[2] != me+"-agent" || parts[3] != "scale" || r.Method != http.MethodPatch {
		relayRefuse(w, "this helper can't do that")
		return
	}
	body, ok := relayBody(w, r)
	if !ok {
		return
	}
	var patch struct {
		Spec struct {
			Replicas *int32 `json:"replicas"`
		} `json:"spec"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&patch); err != nil || patch.Spec.Replicas == nil {
		relayRefuse(w, "a helper may only change its own replicas")
		return
	}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: s.Namespace, Name: parts[2]}}
	sc := &autoscalingv1.Scale{}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := s.Client.SubResource("scale").Get(r.Context(), dep, sc); err != nil {
			return err
		}
		sc.Spec.Replicas = *patch.Spec.Replicas
		return s.Client.SubResource("scale").Update(r.Context(), dep, client.WithSubResourceBody(sc))
	})
	if err != nil {
		relayError(w, err)
		return
	}
	writeJSON(w, sc)
}

// relayBody reads a merge patch, at most relayBodyMax.
func relayBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, string(types.MergePatchType)) {
		relayRefuse(w, "a helper sends merge patches only")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, relayBodyMax+1))
	if err != nil || len(body) > relayBodyMax || !json.Valid(body) {
		relayStatus(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "bad body")
		return nil, false
	}
	return body, true
}

func relayRefuse(w http.ResponseWriter, msg string) {
	relayStatus(w, http.StatusForbidden, metav1.StatusReasonForbidden, msg)
}

// relayError passes the API server's answer on as it gave it.
func relayError(w http.ResponseWriter, err error) {
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		s := st.Status()
		code := int(s.Code)
		if code == 0 {
			code = http.StatusInternalServerError
		}
		relayStatus(w, code, s.Reason, s.Message)
		return
	}
	relayStatus(w, http.StatusBadGateway, metav1.StatusReasonServiceUnavailable, fmt.Sprintf("relay: %v", err))
}

func relayStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Code: int32(code), Reason: reason, Message: msg,
	})
}
