package cmd

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWebapp struct {
	status  int
	body    string
	version string
}

func serveExchange(t *testing.T, w *fakeWebapp) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.version = r.Header.Get("X-Bilt-CLI-Version")
		rw.WriteHeader(w.status)
		_, _ = rw.Write([]byte(w.body))
	}))
	t.Cleanup(server.Close)

	previous := baseURL
	SetBaseURL(server.URL)
	t.Cleanup(func() { baseURL = previous })
}

func TestExchangeSendsTheCLIVersion(t *testing.T) {
	SetVersion("0.3.0", "abc1234", "2026-12-08")
	webapp := &fakeWebapp{status: http.StatusOK, body: `{"api_key":"k","project_id":"p1"}`}
	serveExchange(t, webapp)

	payload, err := exchangeCode("c1")

	require.NoError(t, err)
	assert.Equal(t, "p1", payload.ProjectID)
	assert.Equal(t, "0.3.0", webapp.version)
}

func TestExchangeRefusalCarriesTheServersUpgradeMessage(t *testing.T) {
	serveExchange(t, &fakeWebapp{
		status: http.StatusUpgradeRequired,
		body:   `{"error":"This bilt CLI (0.2.0) is too old. Update to 0.3.0 or newer."}`,
	})

	_, err := exchangeCode("c1")

	var upgrade *upgradeError
	require.ErrorAs(t, err, &upgrade)
	assert.Equal(t, "This bilt CLI (0.2.0) is too old. Update to 0.3.0 or newer.", err.Error())
}

func TestExchangeServerErrorShowsTheServersReason(t *testing.T) {
	serveExchange(t, &fakeWebapp{status: http.StatusBadRequest, body: `{"error":"Missing code parameter"}`})

	_, err := exchangeCode("c1")

	var upgrade *upgradeError
	assert.False(t, errors.As(err, &upgrade))
	assert.EqualError(t, err, "server error (HTTP 400): Missing code parameter")
}

func TestExchangeExpiredCodeKeepsItsOwnWording(t *testing.T) {
	serveExchange(t, &fakeWebapp{status: http.StatusNotFound, body: `{"error":"Code expired or invalid"}`})

	_, err := exchangeCode("c1")

	assert.EqualError(t, err, "build code expired or invalid")
}
