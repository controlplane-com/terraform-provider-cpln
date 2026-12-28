package cpln

import (
	"net/http"
	"strings"
	"testing"

	client "github.com/controlplane-com/terraform-provider-cpln/internal/provider/client"
)

/*** Unit Tests ***/

// TestClientRefreshesAccessToken verifies how the client exchanges a refresh token for an access token.
func TestClientRefreshesAccessToken(t *testing.T) {
	// Outcomes the fake transport can replay
	discovery := fakeOutcome{status: http.StatusOK, body: `{"firebase":{"apiKey":"api-key"}}`}
	refreshed := fakeOutcome{status: http.StatusOK, body: `{"access_token":"new-token"}`}

	// Define the table of cases
	cases := []struct {
		name         string
		outcomes     []fakeOutcome
		wantRequests int
		wantToken    string
		wantErr      string
	}{
		{
			name:         "token is refreshed",
			outcomes:     []fakeOutcome{discovery, refreshed},
			wantRequests: 2,
			wantToken:    "Bearer new-token",
		},
		{
			name:         "discovery is unreachable",
			outcomes:     []fakeOutcome{{err: fakeTimeoutError{}}},
			wantRequests: 1,
			wantErr:      "i/o timeout",
		},
		{
			name:         "discovery is refused",
			outcomes:     []fakeOutcome{{status: http.StatusNotFound, body: `{"message":"not found"}`}},
			wantRequests: 1,
			wantErr:      "discovery status: 404",
		},
		{
			name:         "discovery is not JSON",
			outcomes:     []fakeOutcome{{status: http.StatusOK, body: "<html>"}},
			wantRequests: 1,
			wantErr:      "invalid character",
		},
		{
			name:         "token endpoint is unreachable",
			outcomes:     []fakeOutcome{discovery, {err: fakeTimeoutError{}}},
			wantRequests: 2,
			wantErr:      "i/o timeout",
		},
		{
			name:         "refresh token is refused",
			outcomes:     []fakeOutcome{discovery, {status: http.StatusBadRequest, body: `{"error":{"message":"INVALID_REFRESH_TOKEN"}}`}},
			wantRequests: 2,
			wantErr:      "your session has expired",
		},
		{
			name:         "token endpoint fails",
			outcomes:     []fakeOutcome{discovery, {status: http.StatusServiceUnavailable, body: "unavailable"}},
			wantRequests: 2,
			wantErr:      "token refresh status: 503",
		},
	}

	// Run each case
	for _, tc := range cases {
		// Run the case as a subtest
		t.Run(tc.name, func(t *testing.T) {
			// Point a client at a transport that replays the case outcomes
			transport := &fakeTransport{outcomes: tc.outcomes}
			c := &client.Client{HostURL: "https://api.example.test", RefreshToken: "refresh-token", HTTPClient: &http.Client{Transport: transport}}

			// Refresh the access token
			err := c.MakeAuthorizationHeader()

			// Verify the refresh failed with the expected error or succeeded
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}

			// Verify the stored access token
			if c.Token != tc.wantToken {
				t.Fatalf("token = %q, want %q", c.Token, tc.wantToken)
			}

			// Verify the number of requests that were sent
			if len(transport.requests) != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", len(transport.requests), tc.wantRequests)
			}

			// Verify the discovery request
			if got := transport.requests[0]; got.Method != http.MethodGet || got.URL.String() != "https://api.example.test/discovery" {
				t.Fatalf("discovery request = %s %s", got.Method, got.URL)
			}

			// Stop here when the token endpoint is not expected to be called
			if tc.wantRequests < 2 {
				return
			}

			// Verify the token request carries the API key and content type
			tokenReq := transport.requests[1]
			if tokenReq.Method != http.MethodPost || tokenReq.URL.String() != "https://securetoken.googleapis.com/v1/token?key=api-key" || tokenReq.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("token request = %s %s, content type %q", tokenReq.Method, tokenReq.URL, tokenReq.Header.Get("Content-Type"))
			}

			// Verify the token request carries the refresh token
			if want := `{"grant_type":"refresh_token","refresh_token":"refresh-token"}`; transport.bodies[1] != want {
				t.Fatalf("token request body = %s, want %s", transport.bodies[1], want)
			}
		})
	}
}
