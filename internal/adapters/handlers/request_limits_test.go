package handlers

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Un JSON gigante se corta antes de entrar en memoria, también en los endpoints que no ponen su propio tope.
func TestBodyLimitCutsHugeJSON(t *testing.T) {
	var read int64
	var readErr error
	h := limitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { read, readErr = io.Copy(io.Discard, r.Body) }))
	post := func(contentType string, body io.Reader) {
		r := httptest.NewRequest(http.MethodPost, "/v1/auth/register", body)
		r.Header.Set("Content-Type", contentType)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	post("application/json", strings.NewReader(strings.Repeat("a", 3<<20)))
	if readErr == nil || read > maxJSONBodyBytes {
		t.Fatalf("leyó %d bytes, error %v", read, readErr)
	}
	post("application/json", strings.NewReader(`{"a":1}`))
	if readErr != nil || read != 7 {
		t.Fatalf("un cuerpo normal: %d bytes, %v", read, readErr)
	}
	// Las subidas tienen su propio tope, más grande.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile("image", "foto.jpg")
	_, _ = part.Write(make([]byte, 3<<20))
	mw.Close()
	size := int64(buf.Len())
	post(mw.FormDataContentType(), &buf)
	if readErr != nil || read != size {
		t.Fatalf("una subida: %d de %d bytes, %v", read, size, readErr)
	}
}

type feedsFake struct {
	ports.PostService
	feeds         []string
	pagination    map[string]int
	commentsLimit int
}

func (f *feedsFake) GetFeeds(_ context.Context, _ string, feeds []string, pagination map[string]int) (map[string]ports.FeedData, error) {
	f.feeds, f.pagination = feeds, pagination
	return map[string]ports.FeedData{}, nil
}

func (f *feedsFake) GetPostComments(_ context.Context, _, _ string, limit, _ int) ([]domain.EventComment, int, error) {
	f.commentsLimit = limit
	return nil, 0, nil
}

// Sin sesión, un solo pedido podía lanzar miles de consultas a la vez o pedir la tabla entera.
func TestPostFeedsAreBounded(t *testing.T) {
	svc := &feedsFake{}
	h := NewPostHandler(svc, nil)
	h.GetPosts(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet,
		"/v1/posts?include_feeds="+strings.Repeat("global,", 5000)+"nada,following&global_limit=100000000&following_page=999999999999", nil))
	if strings.Join(svc.feeds, ",") != "global,following" {
		t.Fatalf("feeds: %d", len(svc.feeds))
	}
	if svc.pagination["global_limit"] != 50 {
		t.Fatalf("límite: %d", svc.pagination["global_limit"])
	}
	if page := svc.pagination["following_page"]; page > 1000 {
		t.Fatalf("página: %d", page)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/posts/x/comments?limit=100000000", nil)
	h.GetPostComments(httptest.NewRecorder(), r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, chi.NewRouteContext())))
	if svc.commentsLimit != 100 {
		t.Fatalf("comentarios: %d", svc.commentsLimit)
	}
}

type slowWrongPassword struct {
	ports.AuthService
	mu    sync.Mutex
	tries int
	gate  chan struct{}
}

func (s *slowWrongPassword) Login(context.Context, string, string) (string, *domain.User, error) {
	s.mu.Lock()
	s.tries++
	s.mu.Unlock()
	<-s.gate
	return "", nil, http.ErrNoCookie
}

// Cien intentos a la vez no pueden pasar todos antes de que se cuente el primero.
func TestLoginLimitHoldsUnderConcurrency(t *testing.T) {
	svc := &slowWrongPassword{gate: make(chan struct{})}
	h := NewAuthHandler(svc)
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Login(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/auth/login", strings.NewReader(`{"email":"a@b.uy","password":"x"}`)))
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(svc.gate)
	wg.Wait()
	if svc.tries != 10 {
		t.Fatalf("se probaron %d contraseñas, el tope es 10", svc.tries)
	}
}
