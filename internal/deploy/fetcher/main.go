//go:build linux

// Command dr-secrets runs on the server in front of the app: it reads the
// app's secrets from the cloud's secret manager using the server's own
// identity (an IAM role on AWS, a service account on Google Cloud, a managed
// identity on Azure), puts them in the environment and executes the app. The
// values live only in the app's memory: nothing is written to disk.
//
// pid1 Plan embeds this file and compiles it for the server at deploy
// time. It uses only the standard library.
//
// Usage: dr-secrets CONFIG.json -- COMMAND [ARGS...]
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Config is written by pid1 Plan to /etc/<app>/secrets.json. It holds
// names and locations only, never values.
type Config struct {
	Provider string   `json:"provider"` // aws, gcp, azure
	Region   string   `json:"region,omitempty"`
	Project  string   `json:"project,omitempty"`
	Vault    string   `json:"vault,omitempty"`
	Secrets  []Secret `json:"secrets"`
}

// Secret maps an environment variable to the secret's name in the store.
type Secret struct {
	Env string `json:"env"`
	ID  string `json:"id"`
}

var client = &http.Client{Timeout: 10 * time.Second}

// Service addresses (variables so tests can point them at fakes).
var (
	awsIMDS      = "http://169.254.169.254/latest"
	awsEndpoint  = func(region string) string { return "https://secretsmanager." + region + ".amazonaws.com/" }
	gcpMetadata  = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
	gcpAPI       = "https://secretmanager.googleapis.com"
	azureIMDS    = "http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=" + url.QueryEscape("https://vault.azure.net")
	azureVaultAt = func(vault string) string { return "https://" + vault + ".vault.azure.net" }
)

func main() {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		fmt.Fprintln(os.Stderr, "usage: dr-secrets CONFIG.json -- COMMAND [ARGS...]")
		os.Exit(2)
	}
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		fail(fmt.Errorf("%s: %w", os.Args[1], err))
	}
	env := os.Environ()
	// The metadata service can lag a moment after boot: retry for a while.
	var vals map[string]string
	for attempt := 0; ; attempt++ {
		vals, err = fetchAll(c)
		if err == nil || attempt == 5 {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	if err != nil {
		fail(err)
	}
	for _, s := range c.Secrets {
		env = append(env, s.Env+"="+vals[s.Env])
	}
	fmt.Fprintf(os.Stderr, "dr-secrets: loaded %d secrets from %s\n", len(c.Secrets), c.Provider)
	path, err := exec.LookPath(os.Args[3])
	if err != nil {
		fail(err)
	}
	fail(syscall.Exec(path, os.Args[3:], env))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "dr-secrets:", err)
	os.Exit(1)
}

func fetchAll(c Config) (map[string]string, error) {
	if len(c.Secrets) == 0 {
		return nil, nil
	}
	var get func(id string) (string, error)
	switch c.Provider {
	case "aws":
		creds, err := awsCredentials()
		if err != nil {
			return nil, fmt.Errorf("server identity (IAM role): %w", err)
		}
		get = func(id string) (string, error) { return awsSecret(creds, c.Region, id) }
	case "gcp":
		tok, err := metadataToken(gcpMetadata, "Metadata-Flavor", "Google")
		if err != nil {
			return nil, fmt.Errorf("server identity (service account): %w", err)
		}
		get = func(id string) (string, error) { return gcpSecret(tok, c.Project, id) }
	case "azure":
		tok, err := metadataToken(azureIMDS, "Metadata", "true")
		if err != nil {
			return nil, fmt.Errorf("server identity (managed identity): %w", err)
		}
		get = func(id string) (string, error) { return azureSecret(tok, c.Vault, id) }
	default:
		return nil, fmt.Errorf("unknown provider %q", c.Provider)
	}
	vals := map[string]string{}
	for _, s := range c.Secrets {
		v, err := get(s.ID)
		if err != nil {
			return nil, fmt.Errorf("secret %s: %w", s.Env, err) // never the value
		}
		vals[s.Env] = v
	}
	return vals, nil
}

func do(req *http.Request) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%s %s: %s: %s", req.Method, req.URL.Host, resp.Status, msg)
	}
	return b, nil
}

// --- Google Cloud and Azure: a token from the metadata service, then REST ---

func metadataToken(u, header, value string) (string, error) {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set(header, value)
	b, err := do(req)
	if err != nil {
		return "", err
	}
	var t struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(b, &t); err != nil || t.AccessToken == "" {
		return "", errors.New("no access token in the metadata response")
	}
	return t.AccessToken, nil
}

func gcpSecret(token, project, id string) (string, error) {
	req, _ := http.NewRequest("GET", gcpAPI+"/v1/projects/"+url.PathEscape(project)+"/secrets/"+url.PathEscape(id)+"/versions/latest:access", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	b, err := do(req)
	if err != nil {
		return "", err
	}
	var r struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", err
	}
	v, err := base64.StdEncoding.DecodeString(r.Payload.Data)
	return string(v), err
}

func azureSecret(token, vault, id string) (string, error) {
	req, _ := http.NewRequest("GET", azureVaultAt(vault)+"/secrets/"+url.PathEscape(id)+"?api-version=7.4", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	b, err := do(req)
	if err != nil {
		return "", err
	}
	var r struct {
		Value string `json:"value"`
	}
	return r.Value, json.Unmarshal(b, &r)
}

// --- AWS: role credentials from IMDSv2, then a SigV4-signed request ---

type awsCreds struct{ AccessKeyID, SecretAccessKey, Token string }

func awsCredentials() (awsCreds, error) {
	imds := awsIMDS
	req, _ := http.NewRequest("PUT", imds+"/api/token", nil)
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "300")
	tok, err := do(req)
	if err != nil {
		return awsCreds{}, err
	}
	get := func(path string) ([]byte, error) {
		req, _ := http.NewRequest("GET", imds+path, nil)
		req.Header.Set("X-aws-ec2-metadata-token", string(tok))
		return do(req)
	}
	role, err := get("/meta-data/iam/security-credentials/")
	if err != nil {
		return awsCreds{}, fmt.Errorf("no IAM role attached to this instance: %w", err)
	}
	b, err := get("/meta-data/iam/security-credentials/" + strings.TrimSpace(strings.SplitN(string(role), "\n", 2)[0]))
	if err != nil {
		return awsCreds{}, err
	}
	var c struct{ AccessKeyId, SecretAccessKey, Token string }
	if err := json.Unmarshal(b, &c); err != nil {
		return awsCreds{}, err
	}
	return awsCreds{c.AccessKeyId, c.SecretAccessKey, c.Token}, nil
}

func awsSecret(c awsCreds, region, id string) (string, error) {
	body, _ := json.Marshal(map[string]string{"SecretId": id})
	req, _ := http.NewRequest("POST", awsEndpoint(region), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")
	signV4(req, body, c, region, "secretsmanager", time.Now().UTC())
	b, err := do(req)
	if err != nil {
		return "", err
	}
	var r struct {
		SecretString *string
		SecretBinary []byte
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", err
	}
	if r.SecretString != nil {
		return *r.SecretString, nil
	}
	return string(r.SecretBinary), nil
}

// signV4 adds AWS Signature Version 4 headers to req.
func signV4(req *http.Request, body []byte, c awsCreds, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	date := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)
	if c.Token != "" {
		req.Header.Set("X-Amz-Security-Token", c.Token)
	}
	host := req.URL.Host
	names := []string{"host"}
	headers := map[string]string{"host": host}
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		names = append(names, lk)
		headers[lk] = strings.Join(v, ",")
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, n := range names {
		canonHeaders.WriteString(n + ":" + strings.TrimSpace(headers[n]) + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{req.Method, path, canonicalQuery(req.URL.Query()), canonHeaders.String(), signed, hexSHA(body)}, "\n")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hexSHA([]byte(canonical))
	sig := hex.EncodeToString(hmacSHA(signingKey(c.SecretAccessKey, date, region, service), toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.AccessKeyID+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func signingKey(secret, date, region, service string) []byte {
	k := hmacSHA([]byte("AWS4"+secret), date)
	k = hmacSHA(k, region)
	k = hmacSHA(k, service)
	return hmacSHA(k, "aws4_request")
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, awsEscape(k)+"="+awsEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsEscape(s string) string {
	return strings.NewReplacer("+", "%20", "%7E", "~").Replace(url.QueryEscape(s))
}

func hmacSHA(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func hexSHA(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
