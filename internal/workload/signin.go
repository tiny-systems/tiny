package workload

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/settings"
)

// sessionApp is the app label every session pod carries; the egress
// policy selects on it.
const sessionApp = "tiny-session"

// SignInLabel marks a sign-in pod and names the agent signing in.
const SignInLabel = "tinysystems.io/signin"

// SignInContainer is the sign-in pod's only container.
const SignInContainer = "signin"

// signInDeadline reaps a sign-in pod nobody finished or deleted.
const signInDeadline = 15 * 60

// SignInPod is a short-lived pod where an agent's own CLI signs in: the
// agent image, nothing mounted, no service-account token, and the same
// egress fence and proxy as a session (it carries the session label, so
// the namespace's policy applies). The caller execs SignInScript in it.
func SignInPod(ctx context.Context, c client.Client, ns, name, agent string) (*corev1.Pod, error) {
	proxyEnv, proxyIP := "", ""
	if cfg, err := settings.Load(ctx, c, ns); err == nil && cfg.EgressProxy {
		ip, err := serviceIP(ctx, c, ns, egressService)
		if err != nil {
			return nil, err
		}
		if proxyIP = ip; ip != "" {
			proxyEnv = fmt.Sprintf("http://%s:%d", ip, 3128)
		}
	}
	env := []corev1.EnvVar{{Name: "HOME", Value: "/tmp/home"}}
	if proxyEnv != "" {
		env = append(env, proxyVars(proxyEnv, proxyIP)...)
	}
	image := DefaultAgentImage()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			// No session label: the fleet never mistakes it for a session.
			Labels: map[string]string{appLabel: sessionApp, SignInLabel: agent},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:        ptr(int64(signInDeadline)),
			AutomountServiceAccountToken: ptr(false),
			SecurityContext: &corev1.PodSecurityContext{
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            SignInContainer,
				Image:           image,
				ImagePullPolicy: PullPolicyFor(image),
				Command:         []string{"sleep", fmt.Sprint(signInDeadline)},
				Env:             env,
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsUser:                ptr(AgentUID),
					RunAsNonRoot:             ptr(true),
					AllowPrivilegeEscalation: ptr(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
		},
	}
	proxyDNS(&pod.Spec, ns, proxyIP)
	return pod, nil
}

// SignInScript runs one agent's login ($1: claude, codex or gemini; $2:
// the callback port, Gemini only) and speaks a line protocol on stdout:
//
//	TINY_SIGNIN_URL <url>          the page to sign in at, once
//	TINY_SIGNIN_CREDENTIAL <b64>   what the login produced; the script ends
//	TINY_SIGNIN_FAILED <why>       the login ended without one
//
// Each CLI thinks it opens a browser: BROWSER and xdg-open are a script
// that hands the URL over instead. The CLI's callback listener stays in
// the pod; the caller forwards the port the URL redirects to.
const SignInScript = `set -u
agent=$1 port=${2:-}
d=/tmp/signin
mkdir -p "$HOME" $d && cd $d
printf '#!/bin/sh\nprintf "%%s\\n" "$1" > %s/url.tmp && mv %s/url.tmp %s/url\n' $d $d $d > $d/open
chmod +x $d/open && ln -sf $d/open $d/xdg-open
export PATH=$d:/opt/tiny/bin:$PATH BROWSER=$d/open DISPLAY=:99
out=
case $agent in
gemini)
  mkdir -p "$HOME/.gemini"
  echo '{"security":{"auth":{"selectedType":"oauth-personal"}}}' > "$HOME/.gemini/settings.json"
  (echo y; sleep 900) | OAUTH_CALLBACK_PORT=$port GEMINI_FORCE_FILE_STORAGE=true gemini --skip-trust -p ok > log 2>&1 &
  out=$HOME/.gemini/oauth_creds.json ;;
codex)
  codex -c cli_auth_credentials_store=file login < /dev/null > log 2>&1 &
  out=$HOME/.codex/auth.json ;;
claude)
  sleep 900 | script -qfc "stty cols 2000 rows 50; claude setup-token" log > /dev/null 2>&1 & ;;
*) echo "TINY_SIGNIN_FAILED unknown agent $agent"; exit 1 ;;
esac
pid=$! sent= i=0
plain() { sed 's/\x1b\[[0-9;?]*[a-zA-Z]//g; s/\x1b\][^\x07]*\x07//g; s/\r/\n/g' log 2>/dev/null | grep -v "^[[:space:]]*$" | tail -n 2 | tr -s " \n" " " | cut -c1-300; }
while [ $i -lt 900 ]; do
  if [ -z "$sent" ]; then
    u=$(cat url 2>/dev/null || true)
    [ -n "$u" ] || u=$(grep -o 'https://auth\.openai\.com/oauth/authorize[^ ]*' log 2>/dev/null | head -1)
    if [ -n "$u" ]; then echo "TINY_SIGNIN_URL $u"; sent=1; fi
  fi
  if [ -n "$out" ]; then
    if [ -s "$out" ] && grep -q access_token "$out"; then
      sleep 1
      if ! grep -q refresh_token "$out"; then echo "TINY_SIGNIN_FAILED no refresh token came back"; exit 1; fi
      echo "TINY_SIGNIN_CREDENTIAL $(base64 -w0 "$out")"; exit 0
    fi
  else
    t=$(grep -ao 'sk-ant-oat01-[A-Za-z0-9_-]*' log 2>/dev/null | head -1)
    if [ -n "$t" ]; then echo "TINY_SIGNIN_CREDENTIAL $(printf %s "$t" | base64 -w0)"; exit 0; fi
  fi
  if ! kill -0 $pid 2>/dev/null; then echo "TINY_SIGNIN_FAILED $(plain)"; exit 1; fi
  sleep 1; i=$((i+1))
done
echo "TINY_SIGNIN_FAILED timed out"; exit 1
`
