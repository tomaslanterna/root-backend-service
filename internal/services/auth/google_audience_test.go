package auth

import (
	"context"
	"reflect"
	"testing"
)

func TestGoogleAudiences(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", " web.apps ")
	t.Setenv("GOOGLE_CLIENT_IDS", "ios.apps, ,android.apps")
	if got := googleAudiences(); !reflect.DeepEqual(got, []string{"web.apps", "ios.apps", "android.apps"}) {
		t.Fatalf("googleAudiences() = %v", got)
	}
}

// Sin client ID configurado, idtoken.Validate no revisa la audiencia: el login tiene que rechazar todo.
func TestGoogleLoginWithoutClientIDRejects(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_IDS", "")
	if _, _, err := NewAuthService(nil).GoogleLogin(context.Background(), "cualquier-token"); err == nil || err.Error() != "invalid google token" {
		t.Fatalf("expected invalid google token, got %v", err)
	}
}
