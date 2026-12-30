package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWebapp struct {
	status  int
	body    string
	request string
	version string
	auth    string
}

func serve(t *testing.T, w *fakeWebapp) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.request = r.Method + " " + r.URL.Path
		w.version = r.Header.Get("X-Bilt-CLI-Version")
		w.auth = r.Header.Get("Authorization")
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
	serve(t, webapp)

	payload, err := exchangeCode("c1")

	require.NoError(t, err)
	assert.Equal(t, "p1", payload.ProjectID)
	assert.Equal(t, "0.3.0", webapp.version)
}

func TestExchangeRefusalCarriesTheServersUpgradeMessage(t *testing.T) {
	serve(t, &fakeWebapp{
		status: http.StatusUpgradeRequired,
		body:   `{"error":"This bilt CLI (0.2.0) is too old. Update to 0.3.0 or newer."}`,
	})

	_, err := exchangeCode("c1")

	var refused *serverError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, &serverError{
		status: http.StatusUpgradeRequired,
		reason: "This bilt CLI (0.2.0) is too old. Update to 0.3.0 or newer.",
	}, refused)
}

func TestExchangeServerErrorShowsTheServersReason(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusBadRequest, body: `{"error":"Missing code parameter"}`})

	_, err := exchangeCode("c1")

	assert.EqualError(t, err, "server error (HTTP 400): Missing code parameter")
}

func TestExchangeExpiredCodeKeepsItsOwnWording(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusNotFound, body: `{"error":"Code expired or invalid"}`})

	_, err := exchangeCode("c1")

	assert.EqualError(t, err, "build code expired or invalid")
}

func TestGitTokenIsAskedForWithTheBuildsKey(t *testing.T) {
	webapp := &fakeWebapp{
		status: http.StatusOK,
		body:   `{"token":"jwt","git_remote":"https://git.example/p1.git","variables":{"EXPO_PUBLIC_A":"1"}}`,
	}
	serve(t, webapp)

	source, err := fetchGitToken(context.Background(), "bilt_cli_k")

	require.NoError(t, err)
	assert.Equal(t, &gitSource{
		Token:     "jwt",
		Remote:    "https://git.example/p1.git",
		Variables: map[string]string{"EXPO_PUBLIC_A": "1"},
	}, source)
	assert.Equal(t, "POST /api/cli/git-token", webapp.request)
	assert.Equal(t, "Bearer bilt_cli_k", webapp.auth)
}

func TestAppEnvNamesTheBundleIDOnlyWhenTheOwnerSetOne(t *testing.T) {
	variables := map[string]string{"EXPO_PUBLIC_A": "1"}

	assert.ElementsMatch(t,
		[]string{"EXPO_PUBLIC_A=1", "BILT_IOS_BUNDLE_ID=me.owner.app"}, appEnv(variables, "me.owner.app"))
	assert.Equal(t, []string{"EXPO_PUBLIC_A=1"}, appEnv(variables, ""))
}

func TestGitTokenRefusalShowsTheServersReason(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusUnauthorized, body: `{"error":"This build code has expired."}`})

	_, err := fetchGitToken(context.Background(), "bilt_cli_k")

	assert.EqualError(t, err, "server error (HTTP 401): This build code has expired.")
}
