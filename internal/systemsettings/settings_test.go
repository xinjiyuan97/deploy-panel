package systemsettings

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/xinjiyuan97/deployment/internal/store"
)

func TestSecretsArePreservedAndRedacted(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := New(db)
	ctx := context.Background()

	oauth := DefaultOAuth()
	oauth.Generic.Enabled = true
	oauth.Generic.ClientID = "client"
	oauth.Generic.ClientSecret = "very-secret"
	oauth.Generic.AuthorizationURL = "https://id.example/authorize"
	oauth.Generic.TokenURL = "https://id.example/token"
	oauth.Generic.UserInfoURL = "https://id.example/userinfo"
	got, err := svc.SaveOAuth(ctx, oauth)
	if err != nil {
		t.Fatal(err)
	}
	if got.Generic.ClientSecret != "" || !got.Generic.HasClientSecret {
		t.Fatalf("secret leaked or missing metadata: %+v", got.Generic)
	}

	got.Generic.ClientSecret = ""
	if _, err := svc.SaveOAuth(ctx, got); err != nil {
		t.Fatalf("blank secret should preserve the stored value: %v", err)
	}
	var stored OAuthSettings
	if err := svc.load(ctx, oauthKey, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Generic.ClientSecret != "very-secret" {
		t.Fatal("stored secret was not preserved")
	}
}
