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

// Sin GOOGLE_CLIENT_ID se valida contra el client ID web de root (nunca contra una audiencia vacía, que
// idtoken.Validate no revisa).
func TestGoogleAudiencesDefault(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_IDS", DefaultGoogleClientID+",ios.apps")
	if got := googleAudiences(); !reflect.DeepEqual(got, []string{DefaultGoogleClientID, "ios.apps"}) {
		t.Fatalf("googleAudiences() = %v", got)
	}
}

// Un token que no es de Google se rechaza igual sin GOOGLE_CLIENT_ID.
func TestGoogleLoginWithoutClientIDRejects(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "")
	t.Setenv("GOOGLE_CLIENT_IDS", "")
	if _, _, err := NewAuthService(nil).GoogleLogin(context.Background(), "cualquier-token"); err == nil || err.Error() != "invalid google token" {
		t.Fatalf("expected invalid google token, got %v", err)
	}
}
