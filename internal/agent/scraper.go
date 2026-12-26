package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ios9000/PGPulse_01/internal/connprofile"
)

// scrapeTimeout bounds one request to an agent.
const scrapeTimeout = 10 * time.Second

// Scraper is an HTTP client that fetches metrics from a remote pgpulse-agent.
type Scraper struct {
	baseURL    string
	httpClient *http.Client
	token      func() string // nil: no token is sent
}

// NewScraper creates a Scraper for the agent at baseURL. With the name of a
// connection profile it uses that profile's CA, client certificate and token;
// a profile that is not in profiles is an error, never a connection without it.
func NewScraper(baseURL, profile string, profiles *connprofile.Registry) (*Scraper, error) {
	s := &Scraper{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: scrapeTimeout},
	}
	if profile != "" {
		client, err := profiles.HTTPClient(profile, scrapeTimeout)
		if err != nil {
			return nil, err
		}
		s.httpClient = client
		s.token = profiles.Token(profile)
	}
	return s, nil
}

// ScrapeOS fetches OS metrics from the agent's /metrics/os endpoint.
func (s *Scraper) ScrapeOS(ctx context.Context) (*OSSnapshot, error) {
	var snap OSSnapshot
	if err := s.get(ctx, "/metrics/os", &snap); err != nil {
		return nil, fmt.Errorf("scrape OS metrics: %w", err)
	}
	return &snap, nil
}

// ScrapeCluster fetches cluster metrics from the agent's /metrics/cluster endpoint.
func (s *Scraper) ScrapeCluster(ctx context.Context) (*ClusterSnapshot, error) {
	var snap ClusterSnapshot
	if err := s.get(ctx, "/metrics/cluster", &snap); err != nil {
		return nil, fmt.Errorf("scrape cluster metrics: %w", err)
	}
	return &snap, nil
}

func (s *Scraper) get(ctx context.Context, path string, out any) error {
	resp, err := s.do(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("the agent refused PGPulse with status %d; the agent's log says why", resp.StatusCode)
	default:
		return fmt.Errorf("agent returned status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func (s *Scraper) do(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if s.token != nil {
		req.Header.Set("Authorization", "Bearer "+s.token())
	}
	return s.httpClient.Do(req)
}

// IsAlive checks whether the agent is reachable via its /health endpoint.
func (s *Scraper) IsAlive(ctx context.Context) bool {
	resp, err := s.do(ctx, "/health")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
