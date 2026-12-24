package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

const (
	sourceKindEnvironment = "ENVIRONMENT"
	sourceKindProject     = "PROJECT"

	sourceEnvironmentFlagHelp = "Source environment: name, project/environment or id (repeatable)"
	sourceProjectFlagHelp     = "Source project: name or id (repeatable)"

	removedSourcesTitle     = "Removed since the last deploy (may still connect until the next successful deploy or restart)"
	sourceChangeAppliesInfo = "the change applies at the environment's next successful deploy or restart."

	sourceEditLongHelp = "The API replaces the whole list. An edit made at the same moment from the Console or another command can overwrite this one: list the sources after editing. Every change is in the audit log, with the list before and after."
)

var (
	sourceEnvironments []string
	sourceProjects     []string
)

var errNoAllowedTrafficSources = errors.New("the API returned no allowed traffic sources")
var errNoTrafficSourceCandidates = errors.New("the API returned no allowed traffic source candidates")

var allowedTrafficSourceReasonSentences = map[string]string{
	"NOT_ON_CLUSTER":            "the source has no environment on this cluster: it allows nothing",
	"CHANGED_SINCE_LAST_DEPLOY": "added or changed since the last deploy or restart: it applies at the next one",
	"ENVIRONMENT_STATUS":        "follows the environment's status above",
}

// The kind, state and reason of a source are plain strings, so a value newer than this CLI still prints.
type allowedTrafficSource struct {
	Kind                      string  `json:"kind"`
	Id                        string  `json:"id"`
	Name                      *string `json:"name"`
	Visible                   bool    `json:"visible"`
	ProjectId                 *string `json:"project_id"`
	ProjectName               *string `json:"project_name"`
	ClusterId                 *string `json:"cluster_id"`
	ClusterName               *string `json:"cluster_name"`
	EnvironmentCountOnCluster *int    `json:"environment_count_on_cluster"`
	State                     string  `json:"state"`
	Reason                    *string `json:"reason"`
}

type removedTrafficSource struct {
	Kind    string  `json:"kind"`
	Id      string  `json:"id"`
	Name    *string `json:"name"`
	Visible bool    `json:"visible"`
}

type allowedTrafficSources struct {
	ClusterId              *string                `json:"cluster_id"`
	ClusterName            *string                `json:"cluster_name"`
	Isolation              networkIsolationStatus `json:"isolation"`
	Sources                []allowedTrafficSource `json:"sources"`
	RemovedSinceLastDeploy []removedTrafficSource `json:"removed_since_last_deploy"`
}

type trafficSourceRef struct {
	Kind string
	Id   string
}

type trafficSourceCandidates struct {
	Environments []trafficSourceEnvironmentCandidate `json:"environments"`
	Projects     []trafficSourceProjectCandidate     `json:"projects"`
}

type trafficSourceEnvironmentCandidate struct {
	Id          string `json:"id"`
	Name        string `json:"name"`
	ProjectId   string `json:"project_id"`
	ProjectName string `json:"project_name"`
}

type trafficSourceProjectCandidate struct {
	Id   string `json:"id"`
	Name string `json:"name"`
}

// sourceEntry is what a name is matched against, from the list or from the candidates.
type sourceEntry struct {
	Id      string
	Name    string
	Project string
}

type sourceValues struct {
	Environments []string
	Projects     []string
}

func (v sourceValues) empty() bool {
	return len(v.Environments) == 0 && len(v.Projects) == 0
}

func (v sourceValues) hasName() bool {
	for _, value := range append(append([]string{}, v.Environments...), v.Projects...) {
		if !isUUID(value) {
			return true
		}
	}
	return false
}

type sourceEditPlan struct {
	Sources []trafficSourceRef
	Labels  []string
	Changed []string
	Notes   []string
}

type sourceEditOutcome struct {
	Sources allowedTrafficSources
	Notes   []string
	Updated string
}

// sourceCommandError carries every line a failed command prints on stderr.
type sourceCommandError struct {
	errs  []error
	infos []string
}

func (e *sourceCommandError) Error() string {
	messages := make([]string, 0, len(e.errs))
	for _, err := range e.errs {
		messages = append(messages, err.Error())
	}
	return strings.Join(messages, "\n")
}

func newSourceCommandError(infos []string, errs ...error) *sourceCommandError {
	return &sourceCommandError{errs: errs, infos: infos}
}

type sourcesAPIError struct {
	Status     int
	StatusText string
	Body       []byte
}

func (e *sourcesAPIError) Error() string {
	return utils.ErrorWithDetail(e.StatusText, e.Body).Error()
}

var environmentIsolationSourceCmd = &cobra.Command{
	Use:   "source",
	Short: "Manage the allowed traffic sources of an environment",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		if len(args) == 0 {
			_ = cmd.Help()
			os.Exit(0)
		}
	},
}

func exitOnSourceError(err error) {
	if err == nil {
		return
	}
	var failure *sourceCommandError
	if errors.As(err, &failure) {
		for _, e := range failure.errs {
			utils.PrintlnErrorToStderr(e)
		}
		for _, info := range failure.infos {
			utils.PrintlnInfoToStderr(info)
		}
	} else {
		utils.PrintlnErrorToStderr(err)
	}
	os.Exit(1)
}

func registerSourceFlags(command *cobra.Command) {
	command.Flags().StringVarP(&organizationName, "organization", "o", "", "Organization Name")
	command.Flags().StringVarP(&projectName, "project", "p", "", "Project Name")
	command.Flags().StringVarP(&environmentName, "environment", "e", "", "Environment Name")
	command.Flags().BoolVarP(&jsonFlag, "json", "", false, "JSON output")
}

func registerSourceEditFlags(command *cobra.Command) {
	registerSourceFlags(command)
	command.Flags().StringArrayVar(&sourceEnvironments, "source-environment", nil, sourceEnvironmentFlagHelp)
	command.Flags().StringArrayVar(&sourceProjects, "source-project", nil, sourceProjectFlagHelp)
}

func findEnvironmentForSources(client *qovery.APIClient) (*qovery.Environment, error) {
	_, projectId, err := getOrganizationProjectContextResourcesIds(client)
	if err != nil {
		return nil, lookupError(err)
	}
	environments, _, err := client.EnvironmentsAPI.ListEnvironment(context.Background(), projectId).Execute()
	if err != nil {
		return nil, lookupError(err)
	}
	env := utils.FindByEnvironmentName(environments.GetResults(), environmentName)
	if env == nil {
		return nil, newSourceCommandError(
			[]string{"You can list all environments with: qovery environment list"},
			fmt.Errorf("environment %s not found", environmentName),
		)
	}
	return env, nil
}

// lookupError gives the IP restriction its own message when the API refuses the very first call; any other error is kept as is.
func lookupError(err error) error {
	var openAPIError *qovery.GenericOpenAPIError
	if !errors.As(err, &openAPIError) {
		return err
	}
	failure, ok := ipNotAllowed(&sourcesAPIError{Status: http.StatusForbidden, StatusText: openAPIError.Error(), Body: openAPIError.Body()})
	if !ok {
		return err
	}
	return failure
}

func runSourceList() error {
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return err
	}
	client := utils.GetQoveryClient(tokenType, token)
	env, err := findEnvironmentForSources(client)
	if err != nil {
		return err
	}
	sources, err := getAllowedTrafficSources(client, env.Id)
	if err != nil {
		return sourceReadError(err)
	}
	return printAllowedTrafficSources(sources)
}

func runSourceEdit(add bool) error {
	values := sourceValues{Environments: sourceEnvironments, Projects: sourceProjects}
	if values.empty() {
		return errors.New("pass at least one --source-environment or --source-project")
	}
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return err
	}
	client := utils.GetQoveryClient(tokenType, token)
	env, err := findEnvironmentForSources(client)
	if err != nil {
		return err
	}

	outcome, err := editAllowedTrafficSources(client, env.Id, add, values)
	for _, note := range outcome.Notes {
		utils.PrintlnInfoToStderr(note)
	}
	if err != nil {
		return err
	}
	if outcome.Updated == "" {
		return printAllowedTrafficSources(outcome.Sources)
	}

	message := "Allowed traffic sources updated: " + outcome.Updated
	if jsonFlag {
		utils.PrintlnInfoToStderr(message)
	} else {
		utils.Println(message)
	}
	if err := printAllowedTrafficSources(outcome.Sources); err != nil {
		return err
	}
	utils.PrintlnInfoToStderr(sourceChangeAppliesInfo)
	if !outcome.Sources.Isolation.Isolated {
		utils.PrintlnInfoToStderr("the list is used only while the environment is isolated: " + environmentUpdateIsolatedCommand(organizationName, projectName, env.Name))
	}
	return nil
}

// environmentUpdateIsolatedCommand keeps the organization and project the user gave, each value quoted for a shell.
func environmentUpdateIsolatedCommand(organization string, project string, environment string) string {
	command := "qovery environment update"
	if organization != "" {
		command += " --organization " + demoShellQuote(organization)
	}
	if project != "" {
		command += " --project " + demoShellQuote(project)
	}
	return command + " -e " + demoShellQuote(environment) + " --isolated=true"
}

func printAllowedTrafficSources(sources allowedTrafficSources) error {
	if jsonFlag {
		j, err := json.Marshal(sources)
		if err != nil {
			return err
		}
		utils.Println(string(j))
		return nil
	}

	utils.Println(renderNetworkIsolationStatus(sources.Isolation))
	utils.Println("")
	if len(sources.Sources) == 0 {
		utils.Println("No allowed traffic sources.")
	} else {
		headers, rows := allowedTrafficSourceRows(sources.Sources)
		if err := utils.PrintTable(headers, rows); err != nil {
			return err
		}
	}
	if len(sources.RemovedSinceLastDeploy) > 0 {
		utils.Println("")
		utils.Println(removedSourcesTitle)
		headers, rows := removedTrafficSourceRows(sources.RemovedSinceLastDeploy)
		if err := utils.PrintTable(headers, rows); err != nil {
			return err
		}
	}
	return nil
}

func getAllowedTrafficSources(client *qovery.APIClient, environmentId string) (allowedTrafficSources, error) {
	_, res, err := client.EnvironmentNetworkAPI.GetEnvironmentAllowedTrafficSources(context.Background(), environmentId).Execute()
	body, err := sourcesResponseBody(res, err)
	if err != nil {
		return allowedTrafficSources{}, err
	}
	return decodeAllowedTrafficSources(body)
}

func putAllowedTrafficSources(client *qovery.APIClient, environmentId string, refs []trafficSourceRef) (allowedTrafficSources, error) {
	request := qovery.EnvironmentAllowedTrafficSourcesRequest{Sources: make([]qovery.AllowedTrafficSourceRequest, 0, len(refs))}
	for _, ref := range refs {
		request.Sources = append(request.Sources, qovery.AllowedTrafficSourceRequest{Kind: qovery.AllowedTrafficSourceKind(ref.Kind), Id: ref.Id})
	}
	_, res, err := client.EnvironmentNetworkAPI.EditEnvironmentAllowedTrafficSources(context.Background(), environmentId).EnvironmentAllowedTrafficSourcesRequest(request).Execute()
	body, err := sourcesResponseBody(res, err)
	if err != nil {
		return allowedTrafficSources{}, err
	}
	return decodeAllowedTrafficSources(body)
}

func getTrafficSourceCandidates(client *qovery.APIClient, environmentId string) (trafficSourceCandidates, error) {
	_, res, err := client.EnvironmentNetworkAPI.ListEnvironmentAllowedTrafficSourceCandidates(context.Background(), environmentId).Execute()
	body, err := sourcesResponseBody(res, err)
	if err != nil {
		return trafficSourceCandidates{}, err
	}
	var candidates trafficSourceCandidates
	if json.Unmarshal(body, &candidates) != nil {
		return trafficSourceCandidates{}, errNoTrafficSourceCandidates
	}
	return candidates, nil
}

// sourcesResponseBody reads the raw body: the generated client refuses a 200 holding a kind, state or reason newer than this CLI.
func sourcesResponseBody(res *http.Response, callErr error) ([]byte, error) {
	if res == nil {
		return nil, callErr
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= http.StatusMultipleChoices {
		return nil, &sourcesAPIError{Status: res.StatusCode, StatusText: res.Status, Body: body}
	}
	return body, nil
}

// decodeAllowedTrafficSources takes only a JSON object with an isolation and a sources array, keys matched exactly.
func decodeAllowedTrafficSources(body []byte) (allowedTrafficSources, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return allowedTrafficSources{}, errNoAllowedTrafficSources
	}
	isolation, err := decodeNetworkIsolationStatus(fields["isolation"])
	if err != nil {
		return allowedTrafficSources{}, errNoAllowedTrafficSources
	}
	result := allowedTrafficSources{Isolation: isolation, RemovedSinceLastDeploy: []removedTrafficSource{}}
	if json.Unmarshal(fields["sources"], &result.Sources) != nil || result.Sources == nil {
		return allowedTrafficSources{}, errNoAllowedTrafficSources
	}
	if removed, given := fields["removed_since_last_deploy"]; given && string(removed) != "null" {
		if json.Unmarshal(removed, &result.RemovedSinceLastDeploy) != nil {
			return allowedTrafficSources{}, errNoAllowedTrafficSources
		}
	}
	var cluster struct {
		ClusterId   *string `json:"cluster_id"`
		ClusterName *string `json:"cluster_name"`
	}
	if json.Unmarshal(body, &cluster) != nil {
		return allowedTrafficSources{}, errNoAllowedTrafficSources
	}
	result.ClusterId, result.ClusterName = cluster.ClusterId, cluster.ClusterName
	for _, source := range result.Sources {
		if source.Kind == "" || source.Id == "" {
			return allowedTrafficSources{}, errNoAllowedTrafficSources
		}
	}
	for _, source := range result.RemovedSinceLastDeploy {
		if source.Kind == "" || source.Id == "" {
			return allowedTrafficSources{}, errNoAllowedTrafficSources
		}
	}
	return result, nil
}

func sourceKindWords(kind string) string {
	switch kind {
	case sourceKindEnvironment:
		return "environment"
	case sourceKindProject:
		return "project"
	}
	return "this CLI version doesn't know this kind: run qovery upgrade"
}

func sourceDisplayName(visible bool, name *string, id string) string {
	if !visible || name == nil {
		return "(hidden) " + id
	}
	return *name
}

func allowedTrafficSourceRows(sources []allowedTrafficSource) ([]string, [][]string) {
	rows := make([][]string, 0, len(sources))
	for _, source := range sources {
		project := ""
		if source.Kind == sourceKindEnvironment && source.Visible && source.ProjectName != nil {
			project = *source.ProjectName
		}
		rows = append(rows, []string{
			sourceKindWords(source.Kind),
			sourceDisplayName(source.Visible, source.Name, source.Id),
			project,
			renderSourceState(source.State),
			renderSourceReason(source.Reason),
		})
	}
	return []string{"Kind", "Name", "Project", "State", "Reason"}, rows
}

func removedTrafficSourceRows(sources []removedTrafficSource) ([]string, [][]string) {
	rows := make([][]string, 0, len(sources))
	for _, source := range sources {
		rows = append(rows, []string{sourceKindWords(source.Kind), sourceDisplayName(source.Visible, source.Name, source.Id)})
	}
	return []string{"Kind", "Name"}, rows
}

func renderSourceState(state string) string {
	words, known := networkIsolationStateWords[state]
	if !known {
		words = "this CLI version doesn't know this state: run qovery upgrade"
	}
	return fmt.Sprintf("%s (%s)", words, state)
}

func renderSourceReason(reason *string) string {
	if reason == nil {
		return ""
	}
	sentence, known := allowedTrafficSourceReasonSentences[*reason]
	if !known {
		sentence = "this CLI version doesn't know this reason: run qovery upgrade"
	}
	return fmt.Sprintf("%s (%s)", sentence, *reason)
}

func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, c := range value {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F'):
			return false
		}
	}
	return true
}

// matchSourceName takes the entries named exactly value. An environment value with a "/" also matches as project/environment
// at every "/", so a name holding a "/" still resolves; both kinds of match are kept, each entry once.
func matchSourceName(kind string, value string, entries []sourceEntry) []sourceEntry {
	var matches []sourceEntry
	seen := map[string]bool{}
	keep := func(entry sourceEntry) {
		if !seen[entry.Id] {
			seen[entry.Id] = true
			matches = append(matches, entry)
		}
	}
	for _, entry := range entries {
		if entry.Name == value {
			keep(entry)
		}
	}
	if kind != sourceKindEnvironment {
		return matches
	}
	for i, c := range value {
		if c != '/' {
			continue
		}
		for _, entry := range entries {
			if entry.Project == value[:i] && entry.Name == value[i+1:] {
				keep(entry)
			}
		}
	}
	return matches
}

func describeSourceMatches(kind string, matches []sourceEntry) string {
	described := make([]string, 0, len(matches))
	for _, match := range matches {
		if kind == sourceKindEnvironment {
			described = append(described, fmt.Sprintf("%s/%s (%s)", match.Project, match.Name, match.Id))
		} else {
			described = append(described, fmt.Sprintf("%s (%s)", match.Name, match.Id))
		}
	}
	return strings.Join(described, ", ")
}

func ambiguousSourceError(kind string, value string, matches []sourceEntry) error {
	if kind == sourceKindEnvironment {
		hint := "pass project/environment or the id"
		for _, match := range matches {
			if match.Project+"/"+match.Name == value {
				hint = "pass the id"
			}
		}
		return fmt.Errorf("environment %s matches several environments: %s: %s", value, describeSourceMatches(kind, matches), hint)
	}
	return fmt.Errorf("project %s matches several projects: %s: pass the id", value, describeSourceMatches(kind, matches))
}

func unknownSourceError(kind string, value string) error {
	return fmt.Errorf("source %s %s not found", sourceKindWords(kind), value)
}

func candidateEntries(candidates trafficSourceCandidates, kind string) []sourceEntry {
	var entries []sourceEntry
	if kind == sourceKindEnvironment {
		for _, candidate := range candidates.Environments {
			entries = append(entries, sourceEntry{Id: candidate.Id, Name: candidate.Name, Project: candidate.ProjectName})
		}
		return entries
	}
	for _, candidate := range candidates.Projects {
		entries = append(entries, sourceEntry{Id: candidate.Id, Name: candidate.Name})
	}
	return entries
}

func listEntries(sources []allowedTrafficSource, kind string) []sourceEntry {
	var entries []sourceEntry
	for _, source := range sources {
		if source.Kind != kind || !source.Visible || source.Name == nil {
			continue
		}
		entry := sourceEntry{Id: source.Id, Name: *source.Name}
		if source.ProjectName != nil {
			entry.Project = *source.ProjectName
		}
		entries = append(entries, entry)
	}
	return entries
}

type resolvedSource struct {
	Ref   trafficSourceRef
	Label string
	Name  string
	// Absent is set by remove for a name the candidates know but the list doesn't hold.
	Absent bool
}

// resolveSourceValues turns every value into a pair, or says why it can't: all the errors, not the first.
func resolveSourceValues(add bool, current allowedTrafficSources, candidates trafficSourceCandidates, values sourceValues) ([]resolvedSource, []error) {
	var resolved []resolvedSource
	var errs []error
	for _, group := range []struct {
		kind   string
		values []string
	}{{sourceKindEnvironment, values.Environments}, {sourceKindProject, values.Projects}} {
		for _, value := range group.values {
			if isUUID(value) {
				id := strings.ToLower(value)
				resolved = append(resolved, resolvedSource{Ref: trafficSourceRef{Kind: group.kind, Id: id}, Label: id, Name: id})
				continue
			}
			var matches []sourceEntry
			if add {
				matches = matchSourceName(group.kind, value, candidateEntries(candidates, group.kind))
			} else {
				matches = matchSourceName(group.kind, value, listEntries(current.Sources, group.kind))
			}
			switch {
			case len(matches) > 1:
				errs = append(errs, ambiguousSourceError(group.kind, value, matches))
			case len(matches) == 1:
				label := value
				if matches[0].Name != value {
					label = fmt.Sprintf("%s (%s)", value, matches[0].Name)
				}
				resolved = append(resolved, resolvedSource{Ref: trafficSourceRef{Kind: group.kind, Id: matches[0].Id}, Label: label, Name: matches[0].Name})
			case !add && len(matchSourceName(group.kind, value, candidateEntries(candidates, group.kind))) > 0:
				resolved = append(resolved, resolvedSource{Ref: trafficSourceRef{Kind: group.kind}, Name: value, Absent: true})
			default:
				errs = append(errs, unknownSourceError(group.kind, value))
			}
		}
	}
	return resolved, errs
}

// planSourceEdit builds the list to send: every entry read, in its order, hidden ones included, then the additions.
func planSourceEdit(add bool, current allowedTrafficSources, resolved []resolvedSource) sourceEditPlan {
	plan := sourceEditPlan{}
	listNames := map[trafficSourceRef]string{}
	for _, source := range current.Sources {
		listNames[trafficSourceRef{Kind: source.Kind, Id: source.Id}] = sourceDisplayName(source.Visible, source.Name, source.Id)
	}

	changing := map[trafficSourceRef]bool{}
	var changed []resolvedSource
	for _, target := range resolved {
		if target.Absent {
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s %s is not on the list", sourceKindWords(target.Ref.Kind), target.Name))
			continue
		}
		listName, onList := listNames[target.Ref]
		if onList {
			target.Name = listName
		}
		if _, seen := changing[target.Ref]; seen {
			continue
		}
		changing[target.Ref] = false
		switch {
		case add && onList:
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s %s is already on the list", sourceKindWords(target.Ref.Kind), target.Name))
		case !add && !onList:
			plan.Notes = append(plan.Notes, fmt.Sprintf("%s %s is not on the list", sourceKindWords(target.Ref.Kind), target.Name))
		default:
			changing[target.Ref] = true
			plan.Changed = append(plan.Changed, target.Name)
			changed = append(changed, target)
		}
	}

	for _, source := range current.Sources {
		ref := trafficSourceRef{Kind: source.Kind, Id: source.Id}
		if !add && changing[ref] {
			continue
		}
		plan.Sources = append(plan.Sources, ref)
		plan.Labels = append(plan.Labels, listNames[ref])
	}
	if add {
		for _, target := range changed {
			plan.Sources = append(plan.Sources, target.Ref)
			plan.Labels = append(plan.Labels, target.Label)
		}
	}
	return plan
}

func editAllowedTrafficSources(client *qovery.APIClient, environmentId string, add bool, values sourceValues) (sourceEditOutcome, error) {
	var candidates trafficSourceCandidates
	if values.hasName() {
		var err error
		candidates, err = getTrafficSourceCandidates(client, environmentId)
		if err != nil {
			return sourceEditOutcome{}, sourceReadError(err)
		}
	}
	current, err := getAllowedTrafficSources(client, environmentId)
	if err != nil {
		return sourceEditOutcome{}, sourceReadError(err)
	}

	resolved, errs := resolveSourceValues(add, current, candidates, values)
	if len(errs) > 0 {
		return sourceEditOutcome{}, newSourceCommandError(nil, errs...)
	}
	plan := planSourceEdit(add, current, resolved)
	outcome := sourceEditOutcome{Sources: current, Notes: plan.Notes}
	if len(plan.Changed) == 0 {
		return outcome, nil
	}

	updated, err := putAllowedTrafficSources(client, environmentId, plan.Sources)
	if err != nil {
		return outcome, sourceWriteError(err, plan.Labels)
	}
	outcome.Sources = updated
	if add {
		outcome.Updated = "added " + strings.Join(plan.Changed, ", ")
	} else {
		outcome.Updated = "removed " + strings.Join(plan.Changed, ", ")
	}
	return outcome, nil
}

type sourceForbiddenBody struct {
	Error    string  `json:"error"`
	Message  string  `json:"message"`
	ClientIp *string `json:"client_ip"`
}

func ipNotAllowed(apiErr *sourcesAPIError) (*sourceCommandError, bool) {
	var body sourceForbiddenBody
	if apiErr.Status != http.StatusForbidden || json.Unmarshal(apiErr.Body, &body) != nil || body.Error != "IP_NOT_ALLOWED" {
		return nil, false
	}
	var err error = apiErr
	if body.Message != "" {
		err = errors.New(body.Message)
	}
	address := ""
	if body.ClientIp != nil {
		address = " (" + *body.ClientIp + ")"
	}
	return newSourceCommandError([]string{fmt.Sprintf("the token can't be used from this address%s: it is outside the token's allowed IP ranges.", address)}, err), true
}

func sourceReadError(err error) error {
	var apiErr *sourcesAPIError
	if errors.As(err, &apiErr) {
		if failure, ok := ipNotAllowed(apiErr); ok {
			return failure
		}
	}
	return err
}

type sourceProblemBody struct {
	Errors []struct {
		Code    string `json:"code"`
		Index   *int   `json:"index"`
		Message string `json:"message"`
	} `json:"errors"`
}

func sourceWriteError(err error, labels []string) error {
	var apiErr *sourcesAPIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if failure, ok := ipNotAllowed(apiErr); ok {
		return failure
	}
	if apiErr.Status == http.StatusForbidden {
		return newSourceCommandError([]string{"editing the list needs the MANAGER role on the environment."}, apiErr)
	}
	var problem sourceProblemBody
	if apiErr.Status != http.StatusBadRequest || json.Unmarshal(apiErr.Body, &problem) != nil || len(problem.Errors) == 0 {
		return err
	}
	errs := make([]error, 0, len(problem.Errors))
	for _, e := range problem.Errors {
		line := fmt.Sprintf("%s (%s)", e.Message, e.Code)
		if e.Index != nil && *e.Index >= 0 && *e.Index < len(labels) {
			line = labels[*e.Index] + ": " + line
		}
		errs = append(errs, errors.New(line))
	}
	return newSourceCommandError(nil, errs...)
}

func init() {
	environmentIsolationCmd.AddCommand(environmentIsolationSourceCmd)
}
