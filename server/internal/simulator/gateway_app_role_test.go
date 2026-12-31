package simulator_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/githubnext/gh-cao/server/internal/githubapp"
	"github.com/githubnext/gh-cao/server/internal/simulator"
)

// The production App-role validator must accept the simulator's two roles and
// reject each role when checked as the other, using real App JWTs.
func TestGatewayAPIServesProductionAppRoleValidation(t *testing.T) {
	api, err := simulator.NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	client := func(appID int64) *githubapp.Client {
		t.Helper()
		client, err := githubapp.New(githubapp.Config{
			AppID: appID, BaseURL: server.URL, RequestTimeout: time.Second,
			PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
		})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	for _, test := range []struct {
		app   int64
		role  string
		valid bool
	}{{1, "receive", true}, {2, "dispatch", true}, {2, "receive", false}, {1, "dispatch", false}} {
		if err := client(test.app).ValidateWebhookGatewayRole(t.Context(), test.role); (err == nil) != test.valid {
			t.Fatalf("app %d as %s: err=%v wantValid=%t", test.app, test.role, err, test.valid)
		}
	}
	if err := client(9).ValidateWebhookGatewayRole(t.Context(), "receive"); err == nil {
		t.Fatal("unknown App identity accepted")
	}
}
