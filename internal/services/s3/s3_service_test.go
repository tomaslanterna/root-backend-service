package s3

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestGenerateViewUrlWithCDN(t *testing.T) {
	svc := &s3ServiceImpl{
		bucketName: "test-bucket",
		cdnBaseURL: "https://d123456.cloudfront.net",
	}

	url, err := svc.GenerateViewUrl(context.Background(), "events/banner.jpg", 1*time.Hour)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := "https://d123456.cloudfront.net/events/banner.jpg"
	if url != expected {
		t.Errorf("expected %q, got %q", expected, url)
	}
}

func TestGenerateViewUrlCacheReusesURL(t *testing.T) {
	svc := &s3ServiceImpl{
		bucketName: "test-bucket",
	}

	fakeURL := "https://test-bucket.s3.amazonaws.com/events/1.jpg?signature=first"
	svc.urlCache.Store("events/1.jpg", cachedURL{
		url:       fakeURL,
		expiresAt: time.Now().Add(5 * 24 * time.Hour),
	})

	url, err := svc.GenerateViewUrl(context.Background(), "events/1.jpg", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if url != fakeURL {
		t.Errorf("expected cached URL %q, got %q", fakeURL, url)
	}
}

func TestIsPrivateKey(t *testing.T) {
	for key, want := range map[string]bool{
		"kyc/abc/face.jpg":         true,
		"/kyc/abc/doc_front.png":   true,
		"events/banner.jpg":        false,
		"avatars/kyc.jpg":          false,
		"kycfoo/x.jpg":             false,
		"transfers/proofs/u/a.pdf": true,
		"transfersfoo/x.jpg":       false,
	} {
		if got := IsPrivateKey(key); got != want {
			t.Errorf("IsPrivateKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestGenerateViewUrlKycNeverUsesCDNOrCache(t *testing.T) {
	client := s3.New(s3.Options{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "secret", ""),
	})
	svc := &s3ServiceImpl{
		bucketName:    "test-bucket",
		cdnBaseURL:    "https://d123456.cloudfront.net",
		presignClient: s3.NewPresignClient(client),
	}
	// Una URL vieja en caché no se debe reutilizar para KYC.
	svc.urlCache.Store("kyc/s1/face.jpg", cachedURL{url: "https://cached.example/face.jpg", expiresAt: time.Now().Add(24 * time.Hour)})

	url, err := svc.GenerateViewUrl(context.Background(), "kyc/s1/face.jpg", 7*24*time.Hour)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.HasPrefix(url, "https://d123456.cloudfront.net") || strings.HasPrefix(url, "https://cached.example") {
		t.Fatalf("KYC URL must be a fresh presigned S3 URL, got %q", url)
	}
	if !strings.Contains(url, "X-Amz-Signature=") {
		t.Fatalf("expected a presigned URL, got %q", url)
	}
	if !strings.Contains(url, "X-Amz-Expires=900") {
		t.Fatalf("expected expiry capped at 15 minutes, got %q", url)
	}
}
