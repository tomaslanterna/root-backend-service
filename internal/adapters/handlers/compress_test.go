package handlers

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompressResponsesGzipsJSONWhenAccepted(t *testing.T) {
	payload := map[string]interface{}{"data": strings.Repeat("fiesta ", 500)}
	handler := compressResponses()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respondWithJSON(w, http.StatusOK, payload)
	}))

	request := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected a gzip response, got %d %q", recorder.Code, recorder.Header().Get("Content-Encoding"))
	}
	if recorder.Header().Get("Content-Type") != "application/json" || !strings.Contains(recorder.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("unexpected headers: %v", recorder.Header())
	}
	reader, err := gzip.NewReader(recorder.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "fiesta fiesta") {
		t.Fatalf("unexpected decompressed body: %.80s", body)
	}
	if recorder.Body.Len() >= len(body) {
		t.Fatalf("expected the compressed body (%d) to be smaller than the JSON (%d)", recorder.Body.Len(), len(body))
	}
}

func TestCompressResponsesLeavesOtherRequestsAlone(t *testing.T) {
	cases := []struct {
		name        string
		accept      string
		upgrade     string
		contentType string
	}{
		{name: "client without gzip", accept: "", contentType: "application/json"},
		{name: "image", accept: "gzip", contentType: "image/jpeg"},
		{name: "websocket upgrade", accept: "gzip", upgrade: "websocket", contentType: "application/json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := compressResponses()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
			}))
			request := httptest.NewRequest(http.MethodGet, "/v1/chats/ws", nil)
			if tc.accept != "" {
				request.Header.Set("Accept-Encoding", tc.accept)
			}
			if tc.upgrade != "" {
				request.Header.Set("Upgrade", tc.upgrade)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Header().Get("Content-Encoding") != "" || recorder.Body.Len() != 2048 {
				t.Fatalf("expected an uncompressed body, got %q (%d bytes)", recorder.Header().Get("Content-Encoding"), recorder.Body.Len())
			}
		})
	}
}
