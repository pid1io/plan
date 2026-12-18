//go:build linux

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The signing key example from AWS's Signature Version 4 documentation.
func TestSigningKey(t *testing.T) {
	got := hex.EncodeToString(signingKey("wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "20120215", "us-east-1", "iam"))
	if got != "f4780e2d9f65fa895f9c67b32ce1baf0b0d8a43505a000a1a9e090d414db404d" {
		t.Errorf("signing key = %s", got)
	}
}

// The same GetSecretValue request signed by botocore (AWS's own Python
// library), with the same credentials, body and time.
func TestSignV4MatchesBotocore(t *testing.T) {
	body := []byte(`{"SecretId":"web/dev/DB_PASSWORD"}`)
	req, _ := http.NewRequest("POST", "https://secretsmanager.us-east-1.amazonaws.com/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")
	now := time.Date(2026, 12, 15, 23, 53, 6, 0, time.UTC)
	signV4(req, body, awsCreds{"AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "FQoGZXIvYXdzEXAMPLETOKEN"}, "us-east-1", "secretsmanager", now)
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261215/us-east-1/secretsmanager/aws4_request, " +
		"SignedHeaders=content-type;host;x-amz-date;x-amz-security-token;x-amz-target, " +
		"Signature=aca669fc2e1bf686d781adb6803f7f285d931833839513ec0a5afb3d5e635a33"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization =\n %s\nwant\n %s", got, want)
	}
}

func TestCanonicalQuery(t *testing.T) {
	req, _ := http.NewRequest("GET", "https://x/?b=2&a=1&a=0&c=a b", nil)
	if got := canonicalQuery(req.URL.Query()); got != "a=0&a=1&b=2&c=a%20b" {
		t.Errorf("got %s", got)
	}
	if !strings.Contains(awsEscape("a/b~c"), "%2F") {
		t.Error("slash must be escaped in query values")
	}
}

// fakeClouds serves the metadata and secret APIs of all three clouds.
func fakeClouds(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	// AWS IMDSv2 and Secrets Manager.
	mux.HandleFunc("PUT /aws/api/token", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("imds-token")) })
	mux.HandleFunc("GET /aws/meta-data/iam/security-credentials/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-aws-ec2-metadata-token") != "imds-token" {
			http.Error(w, "no token", 401)
			return
		}
		w.Write([]byte("deployablerepo-web-dev"))
	})
	mux.HandleFunc("GET /aws/meta-data/iam/security-credentials/deployablerepo-web-dev", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"AccessKeyId":"ASIAEXAMPLE","SecretAccessKey":"secret","Token":"session"}`))
	})
	mux.HandleFunc("POST /aws/sm/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ASIAEXAMPLE/") ||
			r.Header.Get("X-Amz-Security-Token") != "session" || r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" {
			http.Error(w, "bad signature", 403)
			return
		}
		var b struct{ SecretId string }
		json.NewDecoder(r.Body).Decode(&b)
		json.NewEncoder(w).Encode(map[string]string{"SecretString": "aws:" + b.SecretId})
	})
	// Google metadata and Secret Manager.
	mux.HandleFunc("GET /gcp/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "missing header", 403)
			return
		}
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("GET /gcp/v1/projects/proj/secrets/{id}/versions/{v}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" || r.PathValue("v") != "latest:access" {
			http.Error(w, "denied", 403)
			return
		}
		data := base64.StdEncoding.EncodeToString([]byte("gcp:" + r.PathValue("id")))
		w.Write([]byte(`{"payload":{"data":"` + data + `"}}`))
	})
	// Azure IMDS and Key Vault.
	mux.HandleFunc("GET /azure/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata") != "true" {
			http.Error(w, "missing header", 400)
			return
		}
		w.Write([]byte(`{"access_token":"az-token"}`))
	})
	mux.HandleFunc("GET /azure/kv/secrets/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer az-token" {
			http.Error(w, "denied", 401)
			return
		}
		w.Write([]byte(`{"value":"azure:` + r.PathValue("id") + `"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	awsIMDS = srv.URL + "/aws"
	awsEndpoint = func(string) string { return srv.URL + "/aws/sm/" }
	gcpMetadata, gcpAPI = srv.URL+"/gcp/token", srv.URL+"/gcp"
	azureIMDS = srv.URL + "/azure/token"
	azureVaultAt = func(string) string { return srv.URL + "/azure/kv" }
}

func TestFetchAllClouds(t *testing.T) {
	fakeClouds(t)
	for _, c := range []Config{
		{Provider: "aws", Region: "us-east-1", Secrets: []Secret{{"DB_PASSWORD", "web/dev/DB_PASSWORD"}}},
		{Provider: "gcp", Project: "proj", Secrets: []Secret{{"DB_PASSWORD", "web-dev-DB_PASSWORD"}}},
		{Provider: "azure", Vault: "kv", Secrets: []Secret{{"DB_PASSWORD", "db-password"}}},
	} {
		vals, err := fetchAll(c)
		if err != nil {
			t.Fatalf("%s: %v", c.Provider, err)
		}
		if want := c.Provider + ":" + c.Secrets[0].ID; vals["DB_PASSWORD"] != want {
			t.Errorf("%s: got %q, want %q", c.Provider, vals["DB_PASSWORD"], want)
		}
	}
	// Errors name the secret, never a value.
	_, err := fetchAll(Config{Provider: "gcp", Project: "other", Secrets: []Secret{{"API_KEY", "x"}}})
	if err == nil || !strings.Contains(err.Error(), "API_KEY") {
		t.Errorf("err = %v", err)
	}
}
