package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type tokenProvider interface {
	Token(context.Context) (string, error)
}

type clientCredentialsTokenProvider struct {
	clientID     string
	clientSecret string
	tokenURL     string
	httpClient   *http.Client

	mu          sync.Mutex
	accessToken string
	expiry      time.Time
}

func newClientCredentialsTokenProvider(clientID, clientSecret, tokenURL string) (*clientCredentialsTokenProvider, error) {
	if clientID == "" || clientSecret == "" {
		return nil, errors.New("missing Kessel client credentials")
	}

	parsed, err := url.Parse(tokenURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return nil, errors.New("missing Kessel token URL")
	}

	return &clientCredentialsTokenProvider{
		clientID:     clientID,
		clientSecret: clientSecret,
		tokenURL:     tokenURL,
		httpClient:   &http.Client{},
	}, nil
}

func (p *clientCredentialsTokenProvider) Token(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.accessToken != "" && time.Now().Add(30*time.Second).Before(p.expiry) {
		return p.accessToken, nil
	}

	token, expiry, err := p.fetch(ctx)
	if err != nil {
		return "", err
	}

	p.accessToken = token
	p.expiry = expiry
	return token, nil
}

func (p *clientCredentialsTokenProvider) fetch(ctx context.Context) (string, time.Time, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", p.clientID)
	form.Set("client_secret", p.clientSecret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("request Kessel access token: %w", err)
	}

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return "", time.Time{}, fmt.Errorf("read Kessel token response: %w", readErr)
	}
	if closeErr != nil {
		return "", time.Time{}, fmt.Errorf("close Kessel token response: %w", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("token endpoint for Kessel returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", time.Time{}, fmt.Errorf("parse Kessel token response: %w", err)
	}
	if payload.AccessToken == "" {
		return "", time.Time{}, errors.New("token response from Kessel did not include an access token")
	}

	expiresIn := payload.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 60
	}

	return payload.AccessToken, time.Now().Add(time.Duration(expiresIn) * time.Second), nil
}
