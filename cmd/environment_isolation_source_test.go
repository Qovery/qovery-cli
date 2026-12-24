package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/qovery/qovery-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	idProd     = "11111111-1111-1111-1111-111111111111"
	idProdB    = "22222222-2222-2222-2222-222222222222"
	idStaging  = "33333333-3333-3333-3333-333333333333"
	idHidden   = "44444444-4444-4444-4444-444444444444"
	idProjectA = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	idProjectB = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	idSlash    = "55555555-5555-5555-5555-555555555555"
)

func strPtr(s string) *string { return &s }

func sourceEnv(id string, name string, project string) allowedTrafficSource {
	return allowedTrafficSource{Kind: sourceKindEnvironment, Id: id, Name: strPtr(name), Visible: true, ProjectName: strPtr(project), State: "APPLIED"}
}

func sourceProject(id string, name string) allowedTrafficSource {
	return allowedTrafficSource{Kind: sourceKindProject, Id: id, Name: strPtr(name), Visible: true, State: "APPLIED"}
}

func sourceHidden(kind string, id string) allowedTrafficSource {
	return allowedTrafficSource{Kind: kind, Id: id, State: "NOT_APPLIED", Reason: strPtr("NOT_ON_CLUSTER")}
}

func sourcesOf(sources ...allowedTrafficSource) allowedTrafficSources {
	return allowedTrafficSources{Isolation: networkIsolationStatus{Isolated: true, State: "APPLIED"}, Sources: sources, RemovedSinceLastDeploy: []removedTrafficSource{}}
}

var testCandidates = trafficSourceCandidates{
	Environments: []trafficSourceEnvironmentCandidate{
		{Id: idProd, Name: "production", ProjectId: idProjectA, ProjectName: "acme"},
		{Id: idProdB, Name: "production", ProjectId: idProjectB, ProjectName: "beta"},
		{Id: idStaging, Name: "staging", ProjectId: idProjectA, ProjectName: "acme"},
		{Id: idSlash, Name: "blue/green", ProjectId: idProjectA, ProjectName: "acme"},
	},
	Projects: []trafficSourceProjectCandidate{{Id: idProjectA, Name: "acme"}, {Id: idProjectB, Name: "beta"}},
}

func refsOf(plan sourceEditPlan) []string {
	var refs []string
	for _, ref := range plan.Sources {
		refs = append(refs, ref.Kind+":"+ref.Id)
	}
	return refs
}

func TestEnvironmentIsolationSourceDecodeValues(t *testing.T) {
	body := `{"cluster_id":null,"cluster_name":"prod-cluster","isolation":{"isolated":true,"state":"QUARANTINED","reason":"NEW_REASON"},
	"sources":[
	 {"kind":"ENVIRONMENT","id":"` + idProd + `","name":"production","visible":true,"project_id":"p","project_name":"acme","cluster_id":null,"cluster_name":null,"environment_count_on_cluster":null,"state":"APPLIED","reason":null},
	 {"kind":"TEAM","id":"x","name":null,"visible":false,"state":"NEW_STATE","reason":"NEW_REASON"}],
	"removed_since_last_deploy":[{"kind":"PROJECT","id":"y","name":null,"visible":false}]}`
	sources, err := decodeAllowedTrafficSources([]byte(body))
	require.NoError(t, err)
	assert.Nil(t, sources.ClusterId)
	assert.Equal(t, "prod-cluster", *sources.ClusterName)
	assert.Equal(t, networkIsolationStatus{Isolated: true, State: "QUARANTINED", Reason: strPtr("NEW_REASON")}, sources.Isolation)
	require.Len(t, sources.Sources, 2)
	assert.Equal(t, "TEAM", sources.Sources[1].Kind)
	assert.Nil(t, sources.Sources[1].Name)
	assert.False(t, sources.Sources[1].Visible)
	require.Len(t, sources.RemovedSinceLastDeploy, 1)
}

func TestEnvironmentIsolationSourceDecodeKnownStatesReasonsAndKinds(t *testing.T) {
	for _, state := range qovery.AllowedEnvironmentNetworkIsolationStateEnumEnumValues {
		_, ok := networkIsolationStateWords[string(state)]
		require.True(t, ok, "no words for state %s", state)
	}
	reasons := map[string]string{
		"NOT_ON_CLUSTER":            "the source has no environment on this cluster: it allows nothing",
		"CHANGED_SINCE_LAST_DEPLOY": "added or changed since the last deploy or restart: it applies at the next one",
		"ENVIRONMENT_STATUS":        "follows the environment's status above",
	}
	require.Len(t, allowedTrafficSourceReasonSentences, len(reasons))
	for reason, sentence := range reasons {
		assert.Equal(t, sentence+" ("+reason+")", renderSourceReason(&reason))
	}
	for _, kind := range qovery.AllowedAllowedTrafficSourceKindEnumValues {
		assert.NotContains(t, sourceKindWords(string(kind)), "doesn't know")
	}
	assert.Equal(t, "this CLI version doesn't know this kind: run qovery upgrade", sourceKindWords("TEAM"))
	assert.Equal(t, "", renderSourceReason(nil))
	assert.Equal(t, "this CLI version doesn't know this state: run qovery upgrade (QUARANTINED)", renderSourceState("QUARANTINED"))
	assert.Equal(t, "this CLI version doesn't know this reason: run qovery upgrade (NEW)", renderSourceReason(strPtr("NEW")))
	assert.Equal(t, "waiting for a redeploy (PENDING_REDEPLOY)", renderSourceState("PENDING_REDEPLOY"))
}

func TestEnvironmentIsolationSourceDecodeRefusesAnIncompleteBody(t *testing.T) {
	isolation := `"isolation":{"isolated":true,"state":"APPLIED"}`
	bodies := []string{
		"",
		"null",
		`[]`,
		`{}`,
		`{` + isolation + `}`,
		`{` + isolation + `,"sources":null}`,
		`{"sources":[]}`,
		`{"isolation":null,"sources":[]}`,
		`{` + isolation + `,"sources":"none"}`,
		`{` + isolation + `,"sources":[{"kind":"ENVIRONMENT","visible":true}]}`,
		`{` + isolation + `,"sources":[],"removed_since_last_deploy":[{"id":"x"}]}`,
		`{` + isolation + `,"sources":[],"cluster_id":3}`,
	}
	for _, body := range bodies {
		_, err := decodeAllowedTrafficSources([]byte(body))
		assert.Equal(t, errNoAllowedTrafficSources, err, "body %q", body)
	}
	sources, err := decodeAllowedTrafficSources([]byte(`{` + isolation + `,"sources":[]}`))
	require.NoError(t, err)
	assert.NotNil(t, sources.Sources)
	assert.NotNil(t, sources.RemovedSinceLastDeploy)
}

func TestEnvironmentIsolationSourceListRows(t *testing.T) {
	sources := []allowedTrafficSource{
		sourceEnv(idProd, "production", "acme"),
		sourceProject(idProjectA, "acme"),
		sourceHidden(sourceKindEnvironment, idHidden),
		{Kind: sourceKindEnvironment, Id: idStaging, Name: strPtr("staging"), Visible: true, ProjectName: strPtr("acme"), State: "PENDING_REDEPLOY", Reason: strPtr("CHANGED_SINCE_LAST_DEPLOY")},
		{Kind: "TEAM", Id: "t", State: "QUARANTINED", Reason: strPtr("NEW")},
	}
	headers, rows := allowedTrafficSourceRows(sources)
	assert.Equal(t, []string{"Kind", "Name", "Project", "State", "Reason"}, headers)
	assert.Equal(t, [][]string{
		{"environment", "production", "acme", "applied (APPLIED)", ""},
		{"project", "acme", "", "applied (APPLIED)", ""},
		{"environment", "(hidden) " + idHidden, "", "not applied (NOT_APPLIED)", "the source has no environment on this cluster: it allows nothing (NOT_ON_CLUSTER)"},
		{"environment", "staging", "acme", "waiting for a redeploy (PENDING_REDEPLOY)", "added or changed since the last deploy or restart: it applies at the next one (CHANGED_SINCE_LAST_DEPLOY)"},
		{"this CLI version doesn't know this kind: run qovery upgrade", "(hidden) t", "", "this CLI version doesn't know this state: run qovery upgrade (QUARANTINED)", "this CLI version doesn't know this reason: run qovery upgrade (NEW)"},
	}, rows)

	headers, rows = removedTrafficSourceRows([]removedTrafficSource{
		{Kind: sourceKindProject, Id: idProjectB, Name: strPtr("beta"), Visible: true},
		{Kind: sourceKindEnvironment, Id: idHidden},
	})
	assert.Equal(t, []string{"Kind", "Name"}, headers)
	assert.Equal(t, [][]string{{"project", "beta"}, {"environment", "(hidden) " + idHidden}}, rows)

	_, rows = allowedTrafficSourceRows(nil)
	assert.Empty(t, rows)
}

func TestEnvironmentIsolationSourceJSONKeepsTheAPIOrderAndNulls(t *testing.T) {
	sources := allowedTrafficSources{
		ClusterName: strPtr("c"),
		Isolation:   networkIsolationStatus{Isolated: false, State: "NOT_APPLIED", Reason: strPtr("ISOLATION_OFF")},
		Sources:     []allowedTrafficSource{sourceHidden(sourceKindProject, "p1")},
		RemovedSinceLastDeploy: []removedTrafficSource{
			{Kind: sourceKindProject, Id: "p2"},
		},
	}
	j, err := json.Marshal(sources)
	require.NoError(t, err)
	assert.Equal(t, `{"cluster_id":null,"cluster_name":"c","isolation":{"isolated":false,"state":"NOT_APPLIED","reason":"ISOLATION_OFF"},`+
		`"sources":[{"kind":"PROJECT","id":"p1","name":null,"visible":false,"project_id":null,"project_name":null,"cluster_id":null,"cluster_name":null,"environment_count_on_cluster":null,"state":"NOT_APPLIED","reason":"NOT_ON_CLUSTER"}],`+
		`"removed_since_last_deploy":[{"kind":"PROJECT","id":"p2","name":null,"visible":false}]}`, string(j))
}

func TestEnvironmentIsolationSourceAddKeepsEveryEntryInOrder(t *testing.T) {
	current := sourcesOf(sourceProject(idProjectB, "beta"), sourceHidden(sourceKindEnvironment, idHidden), sourceEnv(idProd, "production", "acme"))
	resolved := []resolvedSource{
		{Ref: trafficSourceRef{Kind: sourceKindEnvironment, Id: idStaging}, Label: "staging", Name: "staging"},
		{Ref: trafficSourceRef{Kind: sourceKindProject, Id: idProjectA}, Label: "acme", Name: "acme"},
	}
	plan := planSourceEdit(true, current, resolved)
	assert.Equal(t, []string{
		"PROJECT:" + idProjectB, "ENVIRONMENT:" + idHidden, "ENVIRONMENT:" + idProd, "ENVIRONMENT:" + idStaging, "PROJECT:" + idProjectA,
	}, refsOf(plan))
	assert.Equal(t, []string{"beta", "(hidden) " + idHidden, "production", "staging", "acme"}, plan.Labels)
	assert.Equal(t, []string{"staging", "acme"}, plan.Changed)
	assert.Empty(t, plan.Notes)
}

func TestEnvironmentIsolationSourceAddAlreadyOnTheListChangesNothing(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"), sourceHidden(sourceKindProject, idProjectB))
	plan := planSourceEdit(true, current, []resolvedSource{
		{Ref: trafficSourceRef{Kind: sourceKindEnvironment, Id: idProd}, Name: "production"},
		{Ref: trafficSourceRef{Kind: sourceKindProject, Id: idProjectB}, Name: idProjectB},
	})
	assert.Empty(t, plan.Changed)
	assert.Equal(t, []string{"environment production is already on the list", "project (hidden) " + idProjectB + " is already on the list"}, plan.Notes)
}

func TestEnvironmentIsolationSourceAddTwiceTheSameValueAddsItOnce(t *testing.T) {
	target := resolvedSource{Ref: trafficSourceRef{Kind: sourceKindEnvironment, Id: idStaging}, Label: "staging", Name: "staging"}
	plan := planSourceEdit(true, sourcesOf(), []resolvedSource{target, target})
	assert.Equal(t, []string{"ENVIRONMENT:" + idStaging}, refsOf(plan))
	assert.Equal(t, []string{"staging"}, plan.Changed)
}

func TestEnvironmentIsolationSourceRemoveDropsOnlyItsPairs(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"), sourceHidden(sourceKindEnvironment, idHidden), sourceProject(idProd, "same id, other kind"), sourceProject(idProjectA, "acme"))
	plan := planSourceEdit(false, current, []resolvedSource{
		{Ref: trafficSourceRef{Kind: sourceKindEnvironment, Id: idProd}, Name: idProd},
		{Ref: trafficSourceRef{Kind: sourceKindEnvironment, Id: idHidden}, Name: idHidden},
	})
	assert.Equal(t, []string{"PROJECT:" + idProd, "PROJECT:" + idProjectA}, refsOf(plan))
	assert.Equal(t, []string{"production", "(hidden) " + idHidden}, plan.Changed)
	assert.Empty(t, plan.Notes)
}

func TestEnvironmentIsolationSourceRemoveNotOnTheListChangesNothing(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"))
	plan := planSourceEdit(false, current, []resolvedSource{
		{Ref: trafficSourceRef{Kind: sourceKindProject, Id: idProd}, Name: idProd},
		{Name: "staging", Absent: true, Ref: trafficSourceRef{Kind: sourceKindEnvironment}},
	})
	assert.Empty(t, plan.Changed)
	assert.Equal(t, []string{"project " + idProd + " is not on the list", "environment staging is not on the list"}, plan.Notes)
	assert.Equal(t, []string{"ENVIRONMENT:" + idProd}, refsOf(plan))
}

func resolveAdd(t *testing.T, values sourceValues) ([]resolvedSource, []error) {
	t.Helper()
	return resolveSourceValues(true, sourcesOf(), testCandidates, values)
}

func errorTexts(errs []error) []string {
	var texts []string
	for _, err := range errs {
		texts = append(texts, err.Error())
	}
	return texts
}

func TestEnvironmentIsolationSourceResolvesAnIDAsIs(t *testing.T) {
	unknown := "99999999-9999-9999-9999-999999999999"
	resolved, errs := resolveAdd(t, sourceValues{Environments: []string{unknown}, Projects: []string{strings.ToUpper(idProjectA)}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: unknown}, resolved[0].Ref)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindProject, Id: idProjectA}, resolved[1].Ref)
	assert.False(t, isUUID("not-a-uuid"))
	assert.False(t, isUUID(strings.Replace(idProd, "1", "g", 1)))
}

func TestEnvironmentIsolationSourceA1PlainNameUnique(t *testing.T) {
	resolved, errs := resolveAdd(t, sourceValues{Environments: []string{"staging"}, Projects: []string{"beta"}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idStaging}, resolved[0].Ref)
	assert.Equal(t, "staging", resolved[0].Label)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindProject, Id: idProjectB}, resolved[1].Ref)
}

func TestEnvironmentIsolationSourceA1PlainNameInTwoProjectsIsRefused(t *testing.T) {
	_, errs := resolveAdd(t, sourceValues{Environments: []string{"production"}})
	assert.Equal(t, []string{
		"environment production matches several environments: acme/production (" + idProd + "), beta/production (" + idProdB + "): pass project/environment or the id",
	}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA1ProjectSlashEnvironmentResolves(t *testing.T) {
	resolved, errs := resolveAdd(t, sourceValues{Environments: []string{"beta/production"}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idProdB}, resolved[0].Ref)
	assert.Equal(t, "beta/production (production)", resolved[0].Label)
}

func TestEnvironmentIsolationSourceA1NameHoldingASlashResolves(t *testing.T) {
	resolved, errs := resolveAdd(t, sourceValues{Environments: []string{"blue/green", "acme/blue/green"}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idSlash}, resolved[0].Ref)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idSlash}, resolved[1].Ref)

	candidates := trafficSourceCandidates{Environments: []trafficSourceEnvironmentCandidate{
		{Id: idProd, Name: "c/d", ProjectName: "a/b"},
		{Id: idProdB, Name: "b/c/d", ProjectName: "a"},
	}}
	_, errs = resolveSourceValues(true, sourcesOf(), candidates, sourceValues{Environments: []string{"a/b/c/d"}})
	assert.Equal(t, []string{
		"environment a/b/c/d matches several environments: a/b/c/d (" + idProdB + "), a/b/c/d (" + idProd + "): pass the id",
	}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA1NotFound(t *testing.T) {
	_, errs := resolveAdd(t, sourceValues{Environments: []string{"nope", "acme/nope", "gamma/staging"}, Projects: []string{"nope"}})
	assert.Equal(t, []string{
		"source environment nope not found",
		"source environment acme/nope not found",
		"source environment gamma/staging not found",
		"source project nope not found",
	}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA1ProjectNameIsNotSplit(t *testing.T) {
	_, errs := resolveAdd(t, sourceValues{Projects: []string{"acme/production"}})
	assert.Equal(t, []string{"source project acme/production not found"}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA1RemoveUsesTheSameForms(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"), sourceEnv(idProdB, "production", "beta"))
	resolved, errs := resolveSourceValues(false, current, trafficSourceCandidates{}, sourceValues{Environments: []string{"beta/production"}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idProdB}, resolved[0].Ref)
}

func TestEnvironmentIsolationSourceA2NameAmbiguousAmongCandidatesButOnceOnTheListIsRemoved(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"), sourceHidden(sourceKindEnvironment, idHidden))
	resolved, errs := resolveSourceValues(false, current, testCandidates, sourceValues{Environments: []string{"production"}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idProd}, resolved[0].Ref)
	assert.False(t, resolved[0].Absent)
}

func TestEnvironmentIsolationSourceA2NameTwiceOnTheListIsRefused(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"), sourceEnv(idProdB, "production", "beta"))
	_, errs := resolveSourceValues(false, current, testCandidates, sourceValues{Environments: []string{"production"}})
	assert.Equal(t, []string{
		"environment production matches several environments: acme/production (" + idProd + "), beta/production (" + idProdB + "): pass project/environment or the id",
	}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA2NameOnlyAmongTheCandidatesIsNotOnTheList(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"))
	resolved, errs := resolveSourceValues(false, current, testCandidates, sourceValues{Environments: []string{"staging"}, Projects: []string{"beta"}})
	require.Empty(t, errs)
	assert.True(t, resolved[0].Absent)
	assert.True(t, resolved[1].Absent)
	plan := planSourceEdit(false, current, resolved)
	assert.Empty(t, plan.Changed)
	assert.Equal(t, []string{"environment staging is not on the list", "project beta is not on the list"}, plan.Notes)
}

func TestEnvironmentIsolationSourceA2UnknownNameIsAnError(t *testing.T) {
	current := sourcesOf(sourceEnv(idProd, "production", "acme"))
	_, errs := resolveSourceValues(false, current, testCandidates, sourceValues{Environments: []string{"nope"}, Projects: []string{"nope"}})
	assert.Equal(t, []string{"source environment nope not found", "source project nope not found"}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceA2HiddenEntriesAreNeverMatchedByName(t *testing.T) {
	current := sourcesOf(sourceHidden(sourceKindEnvironment, idHidden))
	_, errs := resolveSourceValues(false, current, trafficSourceCandidates{}, sourceValues{Environments: []string{"(hidden) " + idHidden}})
	assert.Len(t, errs, 1)
}

// sourcesMock is the API's allowed traffic sources of one environment: PUT replaces the list, GET returns it.
type sourcesMock struct {
	t        *testing.T
	mu       sync.Mutex
	entries  []allowedTrafficSource
	requests []string
	bodies   []string
	fail     map[string]func(w http.ResponseWriter)
	removed  string
}

func (m *sourcesMock) response() string {
	if m.entries == nil {
		m.entries = []allowedTrafficSource{}
	}
	sources, _ := json.Marshal(m.entries)
	removed := m.removed
	if removed == "" {
		removed = "[]"
	}
	return `{"cluster_id":"cl-1","cluster_name":"cluster","isolation":{"isolated":true,"state":"PENDING_REDEPLOY","reason":"SETTINGS_CHANGED"},"sources":` + string(sources) + `,"removed_since_last_deploy":` + removed + `}`
}

func (m *sourcesMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	m.requests = append(m.requests, r.Method+" "+r.URL.Path)
	m.bodies = append(m.bodies, string(body))
	if fail, ok := m.fail[r.Method]; ok {
		fail(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /environment/env-1/allowedTrafficSources":
		_, _ = w.Write([]byte(m.response()))
	case "GET /environment/env-1/allowedTrafficSourceCandidates":
		candidates, _ := json.Marshal(testCandidates)
		_, _ = w.Write(candidates)
	case "PUT /environment/env-1/allowedTrafficSources":
		var request struct {
			Sources []struct{ Kind, Id string } `json:"sources"`
		}
		assert.NoError(m.t, json.Unmarshal(body, &request))
		known := map[trafficSourceRef]allowedTrafficSource{}
		for _, e := range m.entries {
			known[trafficSourceRef{Kind: e.Kind, Id: e.Id}] = e
		}
		for _, e := range testCandidates.Environments {
			known[trafficSourceRef{Kind: sourceKindEnvironment, Id: e.Id}] = sourceEnv(e.Id, e.Name, e.ProjectName)
		}
		for _, p := range testCandidates.Projects {
			known[trafficSourceRef{Kind: sourceKindProject, Id: p.Id}] = sourceProject(p.Id, p.Name)
		}
		m.entries = []allowedTrafficSource{}
		for _, s := range request.Sources {
			m.entries = append(m.entries, known[trafficSourceRef{Kind: s.Kind, Id: s.Id}])
		}
		_, _ = w.Write([]byte(m.response()))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newSourcesMock(t *testing.T, entries ...allowedTrafficSource) (*sourcesMock, *qovery.APIClient) {
	t.Helper()
	mock := &sourcesMock{t: t, entries: entries, fail: map[string]func(http.ResponseWriter){}}
	server := httptest.NewServer(mock)
	t.Cleanup(server.Close)
	configuration := qovery.NewConfiguration()
	configuration.Servers = qovery.ServerConfigurations{{URL: server.URL}}
	return mock, qovery.NewAPIClient(configuration)
}

func respondWith(status int, contentType string, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestEnvironmentIsolationSourceGetDecodesNewerEnumValues(t *testing.T) {
	mock, client := newSourcesMock(t)
	mock.entries = []allowedTrafficSource{{Kind: "TEAM", Id: "x", State: "QUARANTINED", Reason: strPtr("NEW_REASON")}}
	sources, err := getAllowedTrafficSources(client, "env-1")
	require.NoError(t, err)
	assert.Equal(t, "TEAM", sources.Sources[0].Kind)
	assert.Equal(t, "QUARANTINED", sources.Sources[0].State)
}

func TestEnvironmentIsolationSourceGetWithoutSourcesIsAnError(t *testing.T) {
	_, client := newSourcesMock(t)
	server := httptest.NewServer(http.HandlerFunc(respondWithHandler(http.StatusOK, "application/json", `{"isolation":{"isolated":true,"state":"APPLIED"}}`)))
	t.Cleanup(server.Close)
	configuration := qovery.NewConfiguration()
	configuration.Servers = qovery.ServerConfigurations{{URL: server.URL}}
	_ = client
	_, err := getAllowedTrafficSources(qovery.NewAPIClient(configuration), "env-1")
	assert.Equal(t, errNoAllowedTrafficSources, err)
}

func respondWithHandler(status int, contentType string, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { respondWith(status, contentType, body)(w) }
}

func TestEnvironmentIsolationSourceAddThenListThenRemoveThenList(t *testing.T) {
	mock, client := newSourcesMock(t, sourceHidden(sourceKindEnvironment, idHidden))

	outcome, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{"acme/production"}, Projects: []string{"beta"}})
	require.NoError(t, err)
	assert.Equal(t, "added production, beta", outcome.Updated)
	assert.Empty(t, outcome.Notes)
	require.Len(t, outcome.Sources.Sources, 3)
	assert.Equal(t, []string{
		"GET /environment/env-1/allowedTrafficSourceCandidates",
		"GET /environment/env-1/allowedTrafficSources",
		"PUT /environment/env-1/allowedTrafficSources",
	}, mock.requests)
	assert.JSONEq(t, `{"sources":[{"kind":"ENVIRONMENT","id":"`+idHidden+`"},{"kind":"ENVIRONMENT","id":"`+idProd+`"},{"kind":"PROJECT","id":"`+idProjectB+`"}]}`, mock.bodies[2])

	listed, err := getAllowedTrafficSources(client, "env-1")
	require.NoError(t, err)
	_, rows := allowedTrafficSourceRows(listed.Sources)
	assert.Equal(t, []string{"(hidden) " + idHidden, "production", "beta"}, []string{rows[0][1], rows[1][1], rows[2][1]})

	mock.requests = nil
	outcome, err = editAllowedTrafficSources(client, "env-1", false, sourceValues{Environments: []string{"production"}})
	require.NoError(t, err)
	assert.Equal(t, "removed production", outcome.Updated)
	assert.Equal(t, []string{
		"GET /environment/env-1/allowedTrafficSourceCandidates",
		"GET /environment/env-1/allowedTrafficSources",
		"PUT /environment/env-1/allowedTrafficSources",
	}, mock.requests)
	assert.JSONEq(t, `{"sources":[{"kind":"ENVIRONMENT","id":"`+idHidden+`"},{"kind":"PROJECT","id":"`+idProjectB+`"}]}`, mock.bodies[len(mock.bodies)-1])

	listed, err = getAllowedTrafficSources(client, "env-1")
	require.NoError(t, err)
	_, rows = allowedTrafficSourceRows(listed.Sources)
	assert.Equal(t, []string{"(hidden) " + idHidden, "beta"}, []string{rows[0][1], rows[1][1]})
}

func TestEnvironmentIsolationSourceIDsReadNoCandidates(t *testing.T) {
	mock, client := newSourcesMock(t)
	_, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{idStaging}})
	require.NoError(t, err)
	assert.Equal(t, []string{"GET /environment/env-1/allowedTrafficSources", "PUT /environment/env-1/allowedTrafficSources"}, mock.requests)
}

func TestEnvironmentIsolationSourceNothingToChangeSendsNoPUT(t *testing.T) {
	mock, client := newSourcesMock(t, sourceEnv(idProd, "production", "acme"))

	outcome, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{"acme/production"}})
	require.NoError(t, err)
	assert.Empty(t, outcome.Updated)
	assert.Equal(t, []string{"environment production is already on the list"}, outcome.Notes)
	assert.Len(t, outcome.Sources.Sources, 1)

	outcome, err = editAllowedTrafficSources(client, "env-1", false, sourceValues{Environments: []string{"staging"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"environment staging is not on the list"}, outcome.Notes)
	for _, request := range mock.requests {
		assert.NotContains(t, request, "PUT")
	}
}

func TestEnvironmentIsolationSourceOneBadValueSendsNoPUT(t *testing.T) {
	mock, client := newSourcesMock(t)
	_, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{"staging", "nope"}, Projects: []string{"production"}})
	var failure *sourceCommandError
	require.True(t, errors.As(err, &failure))
	assert.Equal(t, []string{"source environment nope not found", "source project production not found"}, errorTexts(failure.errs))
	for _, request := range mock.requests {
		assert.NotContains(t, request, "PUT")
	}

	_, err = editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{"production"}})
	require.Error(t, err)
	for _, request := range mock.requests {
		assert.NotContains(t, request, "PUT")
	}
}

func TestEnvironmentIsolationSourceRemoveByNameNeedsNoCandidateIDWhenOnTheList(t *testing.T) {
	mock, client := newSourcesMock(t, sourceEnv(idProd, "production", "acme"), sourceEnv(idStaging, "staging", "acme"))
	outcome, err := editAllowedTrafficSources(client, "env-1", false, sourceValues{Environments: []string{"production"}})
	require.NoError(t, err)
	assert.Equal(t, "removed production", outcome.Updated)
	assert.JSONEq(t, `{"sources":[{"kind":"ENVIRONMENT","id":"`+idStaging+`"}]}`, mock.bodies[2])
}

func TestEnvironmentIsolationSourceRemoveToAnEmptyListSendsAnEmptyArray(t *testing.T) {
	mock, client := newSourcesMock(t, sourceProject(idProjectA, "acme"))
	_, err := editAllowedTrafficSources(client, "env-1", false, sourceValues{Projects: []string{idProjectA}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"sources":[]}`, mock.bodies[len(mock.bodies)-1])
}

func putError(t *testing.T, entries []allowedTrafficSource, add bool, values sourceValues, status int, contentType string, body string) *sourceCommandError {
	t.Helper()
	mock, client := newSourcesMock(t, entries...)
	mock.fail["PUT"] = respondWith(status, contentType, body)
	_, err := editAllowedTrafficSources(client, "env-1", add, values)
	require.Error(t, err)
	var failure *sourceCommandError
	if errors.As(err, &failure) {
		return failure
	}
	return &sourceCommandError{errs: []error{err}}
}

func TestEnvironmentIsolationSource400NamesTheRightEntries(t *testing.T) {
	entries := []allowedTrafficSource{sourceHidden(sourceKindEnvironment, idHidden), sourceEnv(idProd, "production", "acme")}
	body := `{"detail":"x","errors":[
	 {"code":"DIFFERENT_CLUSTER","index":2,"kind":"ENVIRONMENT","id":"` + idStaging + `","message":"not on this cluster"},
	 {"code":"SOURCE_NOT_FOUND","index":0,"message":"gone"},
	 {"code":"SELF_REFERENCE","index":1,"message":"itself"},
	 {"code":"SOURCE_NOT_FOUND","index":3,"message":"added by name"},
	 {"code":"TOO_MANY_SOURCES","index":null,"message":"at most 50"},
	 {"code":"NOT_AVAILABLE_YET","message":"engine too old"},
	 {"code":"NEW_CODE","index":9,"message":"out of range"}]}`
	failure := putError(t, entries, true, sourceValues{Environments: []string{"staging", "beta/production"}}, http.StatusBadRequest, "application/problem+json", body)
	assert.Equal(t, []string{
		"staging: not on this cluster (DIFFERENT_CLUSTER)",
		"(hidden) " + idHidden + ": gone (SOURCE_NOT_FOUND)",
		"production: itself (SELF_REFERENCE)",
		"beta/production (production): added by name (SOURCE_NOT_FOUND)",
		"at most 50 (TOO_MANY_SOURCES)",
		"engine too old (NOT_AVAILABLE_YET)",
		"out of range (NEW_CODE)",
	}, errorTexts(failure.errs))
	assert.Empty(t, failure.infos)
}

func TestEnvironmentIsolationSource400WithoutErrorsUsesTheDetail(t *testing.T) {
	for _, body := range []string{`{"detail":"the body can't be read"}`, `{"detail":"x","errors":[]}`, `not json`} {
		failure := putError(t, nil, true, sourceValues{Environments: []string{idStaging}}, http.StatusBadRequest, "application/problem+json", body)
		require.Len(t, failure.errs, 1)
		assert.True(t, strings.HasPrefix(failure.errs[0].Error(), "400 Bad Request: "), failure.errs[0].Error())
	}
	failure := putError(t, nil, true, sourceValues{Environments: []string{idStaging}}, http.StatusBadRequest, "application/problem+json", `{"detail":"the body can't be read"}`)
	assert.Equal(t, "400 Bad Request: the body can't be read", failure.errs[0].Error())
}

const managerHint = "editing the list needs the MANAGER role on the environment."

func TestEnvironmentIsolationSourceA3PutIPNotAllowed(t *testing.T) {
	values := sourceValues{Environments: []string{idStaging}}
	failure := putError(t, nil, true, values, http.StatusForbidden, "application/json", `{"error":"IP_NOT_ALLOWED","message":"your IP is not allowed","client_ip":"203.0.113.7","request_id":"r"}`)
	assert.Equal(t, []string{"your IP is not allowed"}, errorTexts(failure.errs))
	assert.Equal(t, []string{"the token can't be used from this address (203.0.113.7): it is outside the token's allowed IP ranges."}, failure.infos)

	failure = putError(t, nil, true, values, http.StatusForbidden, "application/json", `{"error":"IP_NOT_ALLOWED","message":"your IP is not allowed","client_ip":null}`)
	assert.Equal(t, []string{"the token can't be used from this address: it is outside the token's allowed IP ranges."}, failure.infos)
	assert.NotContains(t, failure.infos, managerHint)
}

func TestEnvironmentIsolationSourceA3PutForbiddenWithoutIPCodeHintsTheRole(t *testing.T) {
	values := sourceValues{Environments: []string{idStaging}}
	for _, body := range []string{"", `{"error":"SOMETHING_ELSE","message":"no"}`, `{"error":{"x":1}}`} {
		failure := putError(t, nil, true, values, http.StatusForbidden, "application/json", body)
		require.Len(t, failure.errs, 1)
		assert.True(t, strings.HasPrefix(failure.errs[0].Error(), "403 Forbidden"), failure.errs[0].Error())
		assert.Equal(t, []string{managerHint}, failure.infos)
	}
}

func TestEnvironmentIsolationSourceA3ReadForbiddenIPNotAllowed(t *testing.T) {
	cases := []struct {
		name     string
		values   sourceValues
		requests []string
	}{
		{"candidates", sourceValues{Environments: []string{"staging"}}, []string{"GET /environment/env-1/allowedTrafficSourceCandidates"}},
		{"list", sourceValues{Environments: []string{idStaging}}, []string{"GET /environment/env-1/allowedTrafficSources"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mock, client := newSourcesMock(t)
			mock.fail["GET"] = respondWith(http.StatusForbidden, "application/json", `{"error":"IP_NOT_ALLOWED","message":"blocked","client_ip":"198.51.100.2"}`)
			_, err := editAllowedTrafficSources(client, "env-1", true, c.values)
			var failure *sourceCommandError
			require.True(t, errors.As(err, &failure))
			assert.Equal(t, []string{"blocked"}, errorTexts(failure.errs))
			assert.Equal(t, []string{"the token can't be used from this address (198.51.100.2): it is outside the token's allowed IP ranges."}, failure.infos)
			assert.NotContains(t, failure.infos, managerHint)
			assert.Equal(t, c.requests, mock.requests)
		})
	}
}

func TestEnvironmentIsolationSourceA3ReadForbiddenOtherwiseIsTheAPIError(t *testing.T) {
	mock, client := newSourcesMock(t)
	mock.fail["GET"] = respondWith(http.StatusForbidden, "application/json", `{"error":"NEW_CODE","message":"nope"}`)
	_, err := getAllowedTrafficSources(client, "env-1")
	require.Error(t, err)
	var failure *sourceCommandError
	assert.False(t, errors.As(sourceReadError(err), &failure))
	assert.True(t, strings.HasPrefix(err.Error(), "403 Forbidden: "), err.Error())
}

func TestEnvironmentIsolationSourceA3UnknownErrorCodeDoesNotFailTheDecode(t *testing.T) {
	for _, body := range []string{`{"error":"BRAND_NEW","message":"m","client_ip":null,"request_id":"r","extra":1}`, `{"error":"IP_NOT_ALLOWED","message":"m","extra":{"a":1}}`} {
		var forbidden sourceForbiddenBody
		require.NoError(t, json.Unmarshal([]byte(body), &forbidden))
	}
	failure := putError(t, nil, true, sourceValues{Environments: []string{idStaging}}, http.StatusForbidden, "application/json", `{"error":"BRAND_NEW","message":"m","client_ip":null,"request_id":"r"}`)
	assert.Equal(t, []string{managerHint}, failure.infos)
}

func TestEnvironmentIsolationSourceOtherFailuresAreErrors(t *testing.T) {
	failure := putError(t, nil, true, sourceValues{Environments: []string{idStaging}}, http.StatusInternalServerError, "", "boom")
	assert.Equal(t, []string{"500 Internal Server Error: boom"}, errorTexts(failure.errs))
	assert.Empty(t, failure.infos)
}

func TestEnvironmentIsolationSourceCommandsRefuseArgsAndNeedAValue(t *testing.T) {
	for _, command := range []interface{ Name() string }{environmentIsolationSourceListCmd, environmentIsolationSourceAddCmd, environmentIsolationSourceRemoveCmd} {
		assert.NotEmpty(t, command.Name())
	}
	require.Error(t, environmentIsolationSourceListCmd.Args(environmentIsolationSourceListCmd, []string{"x"}))
	require.Error(t, environmentIsolationSourceAddCmd.Args(environmentIsolationSourceAddCmd, []string{"x"}))
	require.NoError(t, environmentIsolationSourceRemoveCmd.Args(environmentIsolationSourceRemoveCmd, nil))
	sourceEnvironments, sourceProjects = nil, nil
	assert.EqualError(t, runSourceEdit(true), "pass at least one --source-environment or --source-project")
	assert.EqualError(t, runSourceEdit(false), "pass at least one --source-environment or --source-project")
}

func TestEnvironmentIsolationSourceUpdateCommandKeepsOrganizationAndProject(t *testing.T) {
	assert.Equal(t, "qovery environment update -e my-env --isolated=true", environmentUpdateIsolatedCommand("", "", "my-env"))
	assert.Equal(t, "qovery environment update --organization 'my org' --project p -e 'my env' --isolated=true", environmentUpdateIsolatedCommand("my org", "p", "my env"))
}

func TestEnvironmentIsolationSourceRegistered(t *testing.T) {
	found, _, err := environmentIsolationCmd.Find([]string{"source", "add"})
	require.NoError(t, err)
	assert.Equal(t, environmentIsolationSourceAddCmd, found)
	assert.Equal(t, "Source environment: name, project/environment or id (repeatable)", environmentIsolationSourceAddCmd.Flags().Lookup("source-environment").Usage)
	assert.Equal(t, "Source project: name or id (repeatable)", environmentIsolationSourceRemoveCmd.Flags().Lookup("source-project").Usage)
	assert.Nil(t, environmentIsolationSourceListCmd.Flags().Lookup("source-project"))
}

func TestEnvironmentIsolationSourceUppercaseIDMatchesTheListedEntry(t *testing.T) {
	mock, client := newSourcesMock(t, sourceProject(idProjectA, "acme"), sourceEnv(idProd, "production", "acme"))

	outcome, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Projects: []string{strings.ToUpper(idProjectA)}})
	require.NoError(t, err)
	assert.Empty(t, outcome.Updated)
	assert.Equal(t, []string{"project acme is already on the list"}, outcome.Notes)

	outcome, err = editAllowedTrafficSources(client, "env-1", false, sourceValues{Projects: []string{strings.ToUpper(idProjectA)}})
	require.NoError(t, err)
	assert.Equal(t, "removed acme", outcome.Updated)
	assert.JSONEq(t, `{"sources":[{"kind":"ENVIRONMENT","id":"`+idProd+`"}]}`, mock.bodies[len(mock.bodies)-1])
	require.Len(t, outcome.Sources.Sources, 1)
}

func TestEnvironmentIsolationSourceUppercaseIDIsSentLowercase(t *testing.T) {
	mock, client := newSourcesMock(t)
	_, err := editAllowedTrafficSources(client, "env-1", true, sourceValues{Environments: []string{strings.ToUpper(idStaging)}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"sources":[{"kind":"ENVIRONMENT","id":"`+idStaging+`"}]}`, mock.bodies[len(mock.bodies)-1])
}

func TestEnvironmentIsolationSourceA1LiteralNameAndProjectFormBothMatch(t *testing.T) {
	candidates := trafficSourceCandidates{Environments: []trafficSourceEnvironmentCandidate{
		{Id: idProd, Name: "beta/production", ProjectName: "acme"},
		{Id: idProdB, Name: "production", ProjectName: "beta"},
	}}
	_, errs := resolveSourceValues(true, sourcesOf(), candidates, sourceValues{Environments: []string{"beta/production"}})
	assert.Equal(t, []string{
		"environment beta/production matches several environments: acme/beta/production (" + idProd + "), beta/production (" + idProdB + "): pass the id",
	}, errorTexts(errs))

	resolved, errs := resolveSourceValues(true, sourcesOf(), candidates, sourceValues{Environments: []string{"acme/beta/production", idProdB}})
	require.Empty(t, errs)
	assert.Equal(t, trafficSourceRef{Kind: sourceKindEnvironment, Id: idProd}, resolved[0].Ref)
}

func TestEnvironmentIsolationSourceA1LiteralNameInTwoProjectsAsksForProjectOrID(t *testing.T) {
	candidates := trafficSourceCandidates{Environments: []trafficSourceEnvironmentCandidate{
		{Id: idProd, Name: "a/b", ProjectName: "acme"},
		{Id: idProdB, Name: "a/b", ProjectName: "beta"},
	}}
	_, errs := resolveSourceValues(true, sourcesOf(), candidates, sourceValues{Environments: []string{"a/b"}})
	assert.Equal(t, []string{
		"environment a/b matches several environments: acme/a/b (" + idProd + "), beta/a/b (" + idProdB + "): pass project/environment or the id",
	}, errorTexts(errs))
}

func TestEnvironmentIsolationSourceWordingSaysSuccessfulDeploy(t *testing.T) {
	assert.Equal(t, "Removed since the last deploy (may still connect until the next successful deploy or restart)", removedSourcesTitle)
	assert.Equal(t, "the change applies at the environment's next successful deploy or restart.", sourceChangeAppliesInfo)
}

func lookupClient(t *testing.T, routes map[string]func(http.ResponseWriter)) *qovery.APIClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if route, ok := routes[r.URL.Path]; ok {
			route(w)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	configuration := qovery.NewConfiguration()
	configuration.Servers = qovery.ServerConfigurations{{URL: server.URL}}
	return qovery.NewAPIClient(configuration)
}

func useLookupFlags(t *testing.T) {
	t.Helper()
	organizationName, projectName, environmentName = "org", "proj", "my-env"
	t.Cleanup(func() { organizationName, projectName, environmentName = "", "", "" })
}

func TestEnvironmentIsolationSourceA3IPNotAllowedOnTheLookups(t *testing.T) {
	useLookupFlags(t)
	blocked := respondWith(http.StatusForbidden, "application/json", `{"error":"IP_NOT_ALLOWED","message":"blocked","client_ip":"198.51.100.2","request_id":"r"}`)
	organizations := respondWith(http.StatusOK, "application/json", `{"results":[{"id":"org-1","created_at":"2024-01-01T00:00:00Z","name":"org","plan":"FREE"}]}`)
	projects := respondWith(http.StatusOK, "application/json", `{"results":[{"id":"proj-1","created_at":"2024-01-01T00:00:00Z","name":"proj","associated_environments_count":1,"organization":{"id":"org-1"}}]}`)
	cases := map[string]map[string]func(http.ResponseWriter){
		"organization": {"/organization": blocked},
		"project":      {"/organization": organizations, "/organization/org-1/project": blocked},
		"environment":  {"/organization": organizations, "/organization/org-1/project": projects, "/project/proj-1/environment": blocked},
	}
	for name, routes := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := findEnvironmentForSources(lookupClient(t, routes))
			var failure *sourceCommandError
			require.True(t, errors.As(err, &failure))
			assert.Equal(t, []string{"blocked"}, errorTexts(failure.errs))
			assert.Equal(t, []string{"the token can't be used from this address (198.51.100.2): it is outside the token's allowed IP ranges."}, failure.infos)
		})
	}
}

func TestEnvironmentIsolationSourceOtherLookupFailuresAreKept(t *testing.T) {
	useLookupFlags(t)
	for _, body := range []string{"", `{"error":"BRAND_NEW","message":"no"}`} {
		client := lookupClient(t, map[string]func(http.ResponseWriter){"/organization": respondWith(http.StatusForbidden, "application/json", body)})
		_, err := findEnvironmentForSources(client)
		require.Error(t, err)
		var failure *sourceCommandError
		assert.False(t, errors.As(err, &failure))
		assert.True(t, strings.HasPrefix(err.Error(), "403 Forbidden"), err.Error())
	}
}

func TestEnvironmentIsolationSourceRefusesAnUnknownSubcommand(t *testing.T) {
	require.Error(t, environmentIsolationSourceCmd.Args(environmentIsolationSourceCmd, []string{"nope"}))
	require.NoError(t, environmentIsolationSourceCmd.Args(environmentIsolationSourceCmd, nil))
}
