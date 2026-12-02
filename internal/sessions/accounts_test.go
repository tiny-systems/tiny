package sessions

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

func modelCredential(data map[string]string) *corev1.Secret {
	d := map[string][]byte{}
	for k, v := range data {
		d[k] = []byte(v)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: workload.ModelCredentialSecret}, Data: d}
}

func gatewayOn() map[string]string {
	return map[string]string{keyEgress: trueWord, keyEgressProxy: trueWord, settings.KeyModelGateway: settings.GatewayOAuth}
}

// Accounts are added beside the main credential, listed main first then by
// name, rotated by adding the same name again, and removed by name.
func TestAccountsAddListRemove(t *testing.T) {
	store, c := modelAuthStore(t, switchboard(gatewayOn()), modelCredential(map[string]string{credOAuth: "sk-ant-oat01-main"}))
	ctx := t.Context()
	for _, a := range [][2]string{{"work", "sk-ant-oat01-work"}, {"Spare", "sk-ant-oat01-spare"}} {
		if err := store.AddAccount(ctx, a[0], settings.GatewayOAuth, a[1]); err != nil {
			t.Fatal(err)
		}
	}
	accts, err := store.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	labels := make([]string, 0, len(accts))
	for _, a := range accts {
		labels = append(labels, a.Label)
	}
	if strings.Join(labels, ",") != "main,spare,work" || !accts[0].Main {
		t.Fatalf("accounts = %+v", accts)
	}
	if err := store.AddAccount(ctx, "work", settings.GatewayOAuth, "sk-ant-oat01-rotated"); err != nil {
		t.Fatal(err)
	}
	if got := secretKeys(t, c, workload.ModelCredentialSecret)["account.work.oauth"]; got != "sk-ant-oat01-rotated" {
		t.Fatalf("rotated value = %q", got)
	}
	// Replacing the main token keeps the others.
	if err := store.StoreGatewayCredential(ctx, credOAuth, "sk-ant-oat01-main2"); err != nil {
		t.Fatal(err)
	}
	keys := secretKeys(t, c, workload.ModelCredentialSecret)
	if keys[credOAuth] != "sk-ant-oat01-main2" || keys["account.spare.oauth"] == "" {
		t.Fatalf("after replacing main: %v", keys)
	}
	if err := store.RemoveAccount(ctx, "spare"); err != nil {
		t.Fatal(err)
	}
	if _, still := secretKeys(t, c, workload.ModelCredentialSecret)["account.spare.oauth"]; still {
		t.Fatal("spare not removed")
	}
	if err := store.RemoveAccount(ctx, "main"); err == nil {
		t.Fatal("main must not be removable")
	}
}

func TestAddAccountRefusals(t *testing.T) {
	ctx := t.Context()
	off, _ := modelAuthStore(t, switchboard(map[string]string{keyEgress: trueWord, keyEgressProxy: trueWord}))
	if err := off.AddAccount(ctx, "work", settings.GatewayOAuth, "sk-ant-oat01-x"); !errors.Is(err, ErrAccountsNeedGateway) {
		t.Fatalf("without the gateway: %v", err)
	}
	on, _ := modelAuthStore(t, switchboard(gatewayOn()))
	for name, c := range map[string]struct{ label, kind, value string }{
		"bad name":     {"Work Account!", settings.GatewayOAuth, "sk-ant-oat01-x"},
		"main":         {"main", settings.GatewayOAuth, "sk-ant-oat01-x"},
		"empty":        {"work", settings.GatewayOAuth, " "},
		"other kind":   {"work", settings.GatewayAPIKey, "sk-ant-api03-x"},
		"key as token": {"work", settings.GatewayOAuth, "sk-ant-api03-x"},
		"unknown kind": {"work", "magic", "x"},
	} {
		if err := on.AddAccount(ctx, c.label, c.kind, c.value); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Turning the gateway on again doesn't drop the extra accounts.
func TestGatewayOnKeepsAccounts(t *testing.T) {
	store, c := modelAuthStore(t,
		switchboard(map[string]string{keyEgress: trueWord, keyEgressProxy: trueWord}),
		agentEnv(map[string]string{credOAuth: "sk-ant-oat01-real"}),
		modelCredential(map[string]string{"account.work.oauth": "sk-ant-oat01-work"}))
	if _, err := store.GatewayOn(t.Context()); err != nil {
		t.Fatal(err)
	}
	keys := secretKeys(t, c, workload.ModelCredentialSecret)
	if keys[credOAuth] != "sk-ant-oat01-real" || keys["account.work.oauth"] != "sk-ant-oat01-work" {
		t.Fatalf("keys = %v", keys)
	}
}
