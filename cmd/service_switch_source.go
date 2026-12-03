package cmd

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/pterm/pterm"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"

	"github.com/qovery/qovery-cli/utils"
)

var switchSourceApplication string
var switchSourceContainer string
var switchSourceCronjob string
var switchSourceLifecycle string
var switchSourceImageRegistry string
var switchSourceImageName string
var switchSourceImageTag string
var switchSourceGitRepository string
var switchSourceGitBranch string
var switchSourceGitRootPath string
var switchSourceDockerfilePath string
var switchSourceGitProvider string
var switchSourceGitTokenId string
var switchSourceDeploy bool
var switchSourceAutoDeploy bool
var switchSourceAutoPreview bool

var switchSourceImageFlags = []string{"image-registry", "image-name", "image-tag"}
var switchSourceGitFlags = []string{"git-repository", "git-branch", "git-root-path", "dockerfile-path", "git-provider", "git-token-id"}
var switchSourceTriggerFlags = []string{"auto-deploy", "auto-preview"}

var gitProviderByHost = map[string]qovery.GitProviderEnum{
	"github.com":    qovery.GITPROVIDERENUM_GITHUB,
	"gitlab.com":    qovery.GITPROVIDERENUM_GITLAB,
	"bitbucket.org": qovery.GITPROVIDERENUM_BITBUCKET,
}

var serviceSwitchSourceCmd = &cobra.Command{
	Use:   "switch-source",
	Short: "Switch a service between a Git repository and a container image",
	Long: `Switch an application, a container, a cronjob or a lifecycle job between a Git repository and a container image.
The service keeps its id and its other settings. The switch does not deploy: the next deployment uses the new source.
Auto-deploy and previews keep their stored values, but auto-deploy is turned off for an application switched to an image.
Choose them in the same switch with --auto-deploy and --auto-preview; turn one off with --auto-deploy=false or --auto-preview=false.`,
	Example: `  qovery service switch-source --application web --image-registry docker-hub --image-name acme/web --image-tag 1.4.2
  qovery service switch-source --container api --git-repository https://github.com/acme/api --git-branch main --deploy --watch
  qovery service switch-source --cronjob nightly --git-repository https://github.com/acme/jobs --auto-deploy --auto-preview=false`,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		checkError(validateSwitchSourceFlags(cmd, args))
		client := utils.GetQoveryClientPanicInCaseOfError()
		organizationId, _, envId, err := getOrganizationProjectEnvironmentContextResourcesIds(client)
		checkError(err)

		triggers := newSwitchedTriggers(cmd)
		switch {
		case switchSourceApplication != "":
			switchApplicationSource(client, organizationId, envId, triggers)
		case switchSourceContainer != "":
			switchContainerSource(client, organizationId, envId, triggers)
		case switchSourceCronjob != "":
			switchJobSource(client, organizationId, envId, triggers, "Cronjob", switchSourceCronjob, ListCronjobs)
		default:
			switchJobSource(client, organizationId, envId, triggers, "Lifecycle", switchSourceLifecycle, ListLifecycleJobs)
		}
	},
}

func validateSwitchSourceFlags(cmd *cobra.Command, args []string) error {
	services := 0
	for _, name := range []string{switchSourceApplication, switchSourceContainer, switchSourceCronjob, switchSourceLifecycle} {
		if name != "" {
			services++
		}
	}
	if services == 0 {
		return fmt.Errorf("name the service to switch with one of --application, --container, --cronjob or --lifecycle")
	}
	if services > 1 {
		return fmt.Errorf("use only one of --application, --container, --cronjob or --lifecycle")
	}

	imageFlags := changedFlags(cmd, switchSourceImageFlags)
	gitFlags := changedFlags(cmd, switchSourceGitFlags)
	switch {
	case imageFlags > 0 && gitFlags > 0:
		return fmt.Errorf("use either the image flags (--image-registry, --image-name, --image-tag) or the Git flags (--git-repository, --git-branch, --git-root-path, --dockerfile-path, --git-provider, --git-token-id), not both")
	case imageFlags == 0 && gitFlags == 0:
		return fmt.Errorf("give the new source: --image-registry, --image-name and --image-tag, or --git-repository")
	case imageFlags > 0 && (switchSourceImageRegistry == "" || switchSourceImageName == "" || switchSourceImageTag == ""):
		return fmt.Errorf("--image-registry, --image-name and --image-tag are all required to switch to an image")
	case gitFlags > 0 && switchSourceGitRepository == "":
		return fmt.Errorf("--git-repository is required to switch to Git")
	case switchSourceGitProvider != "" && !qovery.GitProviderEnum(switchSourceGitProvider).IsValid():
		return fmt.Errorf("--git-provider must be GITHUB, GITLAB or BITBUCKET")
	case watchFlag && !switchSourceDeploy:
		return fmt.Errorf("--watch only applies with --deploy")
	// pflag reads "--auto-preview false" as the trigger on, followed by an argument
	case len(args) > 0 && changedFlags(cmd, switchSourceTriggerFlags) > 0:
		return fmt.Errorf("unexpected argument %s: give a trigger its value with =, as in --auto-deploy=false or --auto-preview=true", args[0])
	// q-core stores this switch with auto_deploy off, then refuses the edit that turns it on: the switch would be half done
	case switchSourceApplication != "" && imageFlags > 0 && switchSourceAutoDeploy:
		return fmt.Errorf("an application running a registry image cannot have auto-deploy on: deploy a new tag from your CI instead (qovery application deploy --tag)")
	}

	return nil
}

func changedFlags(cmd *cobra.Command, names []string) int {
	changed := 0
	for _, name := range names {
		if cmd.Flags().Changed(name) {
			changed++
		}
	}
	return changed
}

// switchedSource is the new source of the service: a Git repository when git is set, an image otherwise.
type switchedSource struct {
	registry  *qovery.ContainerRegistryResponse
	imageName string
	tag       string
	git       *qovery.ContainerGitRepositorySourceRequest
}

func newSwitchedSource(client *qovery.APIClient, organizationId string, storedProvider *qovery.GitProviderEnum, storedToken qovery.NullableString) switchedSource {
	if switchSourceGitRepository == "" {
		registry := findContainerRegistry(client, organizationId, switchSourceImageRegistry)
		if registry == nil {
			utils.PrintlnError(fmt.Errorf("container registry %s not found", switchSourceImageRegistry))
			utils.PrintlnInfo("You can list all container registries with: qovery container registry list")
			os.Exit(1)
		}
		return switchedSource{registry: registry, imageName: switchSourceImageName, tag: switchSourceImageTag}
	}

	provider, token, err := switchedGitProvider(switchSourceGitRepository, switchSourceGitProvider, switchSourceGitTokenId, storedProvider, storedToken)
	checkError(err)
	git := &qovery.ContainerGitRepositorySourceRequest{
		Url:            switchSourceGitRepository,
		RootPath:       &switchSourceGitRootPath,
		GitTokenId:     token,
		Provider:       provider,
		DockerfilePath: switchSourceDockerfilePath,
	}
	if switchSourceGitBranch != "" {
		git.Branch = &switchSourceGitBranch
	}
	return switchedSource{git: git}
}

// switchedGitProvider is --git-provider, else the provider of a github.com, gitlab.com or bitbucket.org repository,
// else the stored provider of a service already on Git. The stored Git token is kept while the provider stays;
// --git-token-id replaces it.
func switchedGitProvider(repositoryUrl string, flagProvider string, flagTokenId string, storedProvider *qovery.GitProviderEnum, storedToken qovery.NullableString) (qovery.GitProviderEnum, qovery.NullableString, error) {
	provider := qovery.GitProviderEnum(flagProvider)
	if provider == "" {
		provider = providerFromHost(repositoryUrl)
	}
	if provider == "" && storedProvider != nil {
		provider = *storedProvider
	}
	if provider == "" {
		return "", qovery.NullableString{}, fmt.Errorf("cannot tell the Git provider of %s: pass --git-provider GITHUB, GITLAB or BITBUCKET", repositoryUrl)
	}

	var token qovery.NullableString
	if storedProvider != nil && provider == *storedProvider {
		token = storedToken
	}
	if flagTokenId != "" {
		token = *qovery.NewNullableString(&flagTokenId)
	}
	return provider, token, nil
}

func providerFromHost(repositoryUrl string) qovery.GitProviderEnum {
	parsed, err := url.Parse(repositoryUrl)
	if err != nil {
		return ""
	}
	return gitProviderByHost[strings.ToLower(parsed.Hostname())]
}

func findContainerRegistry(client *qovery.APIClient, organizationId string, nameOrId string) *qovery.ContainerRegistryResponse {
	registries, _, err := client.ContainerRegistriesAPI.ListContainerRegistry(context.Background(), organizationId).Execute()
	checkError(err)

	for _, registry := range registries.GetResults() {
		if registry.Id == nameOrId || registry.GetName() == nameOrId {
			return &registry
		}
	}

	return nil
}

func (source switchedSource) containerSource() *qovery.ContainerSourceRequest {
	if source.git != nil {
		return &qovery.ContainerSourceRequest{ContainerSourceRequestOneOf1: &qovery.ContainerSourceRequestOneOf1{GitRepository: *source.git}}
	}

	return &qovery.ContainerSourceRequest{ContainerSourceRequestOneOf: &qovery.ContainerSourceRequestOneOf{
		Image: qovery.ContainerSourceRequestOneOfImage{RegistryId: source.registry.Id, ImageName: source.imageName, Tag: source.tag},
	}}
}

func (source switchedSource) jobSource() *qovery.JobRequestAllOfSource {
	jobSource := &qovery.JobRequestAllOfSource{}
	if source.git != nil {
		jobSource.Docker.Set(&qovery.JobRequestAllOfSourceDocker{
			GitRepository: &qovery.ApplicationGitRepositoryRequest{
				Url:        source.git.Url,
				Branch:     source.git.Branch,
				RootPath:   source.git.RootPath,
				GitTokenId: source.git.GitTokenId,
				Provider:   source.git.Provider,
			},
			DockerfilePath: *qovery.NewNullableString(&source.git.DockerfilePath),
		})
	} else {
		jobSource.Image.Set(&qovery.JobRequestAllOfSourceImage{
			ImageName:  &source.imageName,
			Tag:        &source.tag,
			RegistryId: &source.registry.Id,
		})
	}
	return jobSource
}

func (source switchedSource) label() string {
	if source.git == nil {
		return fmt.Sprintf("the image %s:%s from registry %s", source.imageName, source.tag, source.registry.GetName())
	}
	if source.git.Branch == nil {
		return "Git " + source.git.Url
	}
	return fmt.Sprintf("Git %s (branch %s)", source.git.Url, *source.git.Branch)
}

// switchedCommit is the commit --deploy deploys: the newest of the new branch for a Git source.
func (source switchedSource) switchedCommit() string {
	if source.git == nil {
		return ""
	}
	return utils.LatestCommitKeyword
}

// switchedTriggers are --auto-deploy and --auto-preview: nil when the flag is not given.
type switchedTriggers struct {
	autoDeploy  *bool
	autoPreview *bool
}

func newSwitchedTriggers(cmd *cobra.Command) switchedTriggers {
	var triggers switchedTriggers
	if cmd.Flags().Changed("auto-deploy") {
		triggers.autoDeploy = &switchSourceAutoDeploy
	}
	if cmd.Flags().Changed("auto-preview") {
		triggers.autoPreview = &switchSourceAutoPreview
	}
	return triggers
}

func (triggers switchedTriggers) replaceStored(autoDeploy *qovery.NullableBool, autoPreview **bool) {
	if triggers.autoDeploy != nil {
		autoDeploy.Set(triggers.autoDeploy)
	}
	if triggers.autoPreview != nil {
		*autoPreview = triggers.autoPreview
	}
}

// applicationSwitchRequest keeps the stored fields but the flat Git ones, which the API refuses with an image
// source and could take as a second change with a Git one. auto_deploy and auto_preview are sent as stored, or as
// --auto-deploy and --auto-preview give them; without --auto-deploy, auto_deploy is false with an image: the API
// refuses true there. gpu, icon_uri and cpu_architecture, absent from the update request, are copied: q-core resets
// them when left out.
func applicationSwitchRequest(application *qovery.Application, source switchedSource, triggers switchedTriggers) (qovery.ApplicationEditRequest, error) {
	req, err := applicationEditRequest(application, "")
	req.Source = source.containerSource()
	req.GitRepository = nil
	req.DockerfilePath.Unset()
	if source.git == nil {
		req.AutoDeploy = *qovery.NewNullableBool(qovery.PtrBool(false))
	}
	triggers.replaceStored(&req.AutoDeploy, &req.AutoPreview)
	req.Gpu, req.IconUri = application.Gpu, storedIconUri(application.IconUri)
	req.CpuArchitecture = storedCpuArchitecture(application.CpuArchitecture)
	return req, err
}

func containerSwitchRequest(container *qovery.ContainerResponse, source switchedSource, triggers switchedTriggers) qovery.ContainerRequest {
	req := containerEditRequest(container, container.ImageName, container.Tag)
	req.RegistryId, req.ImageName, req.Tag = nil, nil, nil
	req.Ports = storedPorts(container.Ports)
	req.Source = source.containerSource()
	triggers.replaceStored(&req.AutoDeploy, &req.AutoPreview)
	req.Gpu, req.IconUri = &container.Gpu, storedIconUri(container.IconUri)
	req.CpuArchitecture = storedCpuArchitecture(container.CpuArchitecture)
	return req
}

func jobSwitchRequest(job *qovery.JobResponse, source switchedSource, triggers switchedTriggers) qovery.JobRequest {
	req := utils.ToJobRequest(*job)
	req.Source = source.jobSource()
	triggers.replaceStored(&req.AutoDeploy, &req.AutoPreview)
	if cronjob := job.CronJobResponse; cronjob != nil {
		req.Gpu, req.IconUri = &cronjob.Gpu, storedIconUri(cronjob.IconUri)
		req.CpuArchitecture = storedCpuArchitecture(cronjob.CpuArchitecture)
		req.Schedule.Cronjob.Timezone = &cronjob.Schedule.Cronjob.Timezone
	} else {
		req.Gpu, req.IconUri = &job.LifecycleJobResponse.Gpu, storedIconUri(job.LifecycleJobResponse.IconUri)
		req.CpuArchitecture = storedCpuArchitecture(job.LifecycleJobResponse.CpuArchitecture)
	}
	return req
}

// storedPorts sends each port with its id and public path: without them q-core recreates the port, the routes pinned
// to it fall back to the default port and its public path is cleared.
func storedPorts(ports []qovery.ServicePort) []qovery.ServicePortRequestPortsInner {
	var request []qovery.ServicePortRequestPortsInner
	for _, port := range ports {
		request = append(request, qovery.ServicePortRequestPortsInner{
			Id:                 &port.Id,
			Name:               port.Name,
			InternalPort:       port.InternalPort,
			ExternalPort:       port.ExternalPort,
			PubliclyAccessible: port.PubliclyAccessible,
			IsDefault:          port.IsDefault,
			Protocol:           &port.Protocol,
			PublicPath:         port.PublicPath,
			PublicPathRewrite:  port.PublicPathRewrite,
		})
	}
	return request
}

func storedCpuArchitecture(cpuArchitecture qovery.NullableCpuArchitectureEnum) qovery.NullableCpuArchitectureEnum {
	if cpuArchitecture.Get() == nil {
		return qovery.NullableCpuArchitectureEnum{}
	}
	return cpuArchitecture
}

// triggersReset tells whether the API answered another auto_deploy or auto_preview than the one sent: on a switch,
// q-core takes a value equal to the stored one as left out and turns the trigger off.
func triggersReset(sentAutoDeploy *bool, sentAutoPreview *bool, autoDeploy *bool, autoPreview *bool) bool {
	differs := func(sent *bool, got *bool) bool { return sent != nil && (got == nil || *got != *sent) }
	return differs(sentAutoDeploy, autoDeploy) || differs(sentAutoPreview, autoPreview)
}

// storedIconUri leaves out an icon the API did not return, so q-core picks its default.
func storedIconUri(iconUri string) *string {
	if iconUri == "" {
		return nil
	}
	return &iconUri
}

func printSwitchedSource(kind string, name string, source switchedSource) {
	utils.Println(fmt.Sprintf("%s %s switched to %s", kind, pterm.FgBlue.Sprintf("%s", name), source.label()))
	if !switchSourceDeploy {
		utils.PrintlnInfo("Not deployed: the next deployment uses the new source")
	}
}

func deploySwitchedService(client *qovery.APIClient, envId string, serviceId string, kind string, name string, deploy func() error) {
	watch := utils.NewServicesWatch(client, envId, []string{serviceId}, watchFlag)
	checkError(deploy())
	utils.Println(fmt.Sprintf("Request to deploy %s %s has been queued..", strings.ToLower(kind), pterm.FgBlue.Sprintf("%s", name)))
	watch.Wait(qovery.STATEENUM_DEPLOYED)
}

func switchApplicationSource(client *qovery.APIClient, organizationId string, envId string, triggers switchedTriggers) {
	applications, _, err := client.ApplicationsAPI.ListApplication(context.Background(), envId).Execute()
	checkError(err)
	application := utils.FindByApplicationName(applications.GetResults(), switchSourceApplication)
	if application == nil {
		utils.PrintlnError(fmt.Errorf("application %s not found", switchSourceApplication))
		utils.PrintlnInfo("You can list all applications with: qovery application list")
		os.Exit(1)
	}

	var storedProvider *qovery.GitProviderEnum
	var storedToken qovery.NullableString
	if application.GitRepository != nil {
		storedProvider, storedToken = &application.GitRepository.Provider, application.GitRepository.GitTokenId
	}
	source := newSwitchedSource(client, organizationId, storedProvider, storedToken)

	req, err := applicationSwitchRequest(application, source, triggers)
	checkError(err)
	edit := func() *qovery.Application {
		switched, _, err := client.ApplicationMainCallsAPI.EditApplication(context.Background(), application.Id).ApplicationEditRequest(req).Execute()
		checkError(utils.WithAPIErrorDetail(err))
		return switched
	}
	switched := edit()
	if triggersReset(req.AutoDeploy.Get(), req.AutoPreview, switched.AutoDeploy, switched.AutoPreview) {
		switched = edit()
	}
	printSwitchedSource("Application", application.Name, source)
	if switchSourceDeploy {
		deploySwitchedService(client, envId, application.Id, "Application", application.Name, func() error {
			return utils.DeployApplications(client, envId, []*qovery.Application{switched}, source.switchedCommit(), "")
		})
	}
}

func switchContainerSource(client *qovery.APIClient, organizationId string, envId string, triggers switchedTriggers) {
	containers, _, err := client.ContainersAPI.ListContainer(context.Background(), envId).Execute()
	checkError(err)
	container := utils.FindByContainerName(containers.GetResults(), switchSourceContainer)
	if container == nil {
		utils.PrintlnError(fmt.Errorf("container %s not found", switchSourceContainer))
		utils.PrintlnInfo("You can list all containers with: qovery container list")
		os.Exit(1)
	}

	var storedProvider *qovery.GitProviderEnum
	var storedToken qovery.NullableString
	if repository := utils.GetContainerGitRepository(container); repository != nil {
		storedProvider, storedToken = &repository.Provider, repository.GitTokenId
	}
	source := newSwitchedSource(client, organizationId, storedProvider, storedToken)

	req := containerSwitchRequest(container, source, triggers)
	edit := func() *qovery.ContainerResponse {
		switched, _, err := client.ContainerMainCallsAPI.EditContainer(context.Background(), container.Id).ContainerRequest(req).Execute()
		checkError(utils.WithAPIErrorDetail(err))
		return switched
	}
	switched := edit()
	if triggersReset(req.AutoDeploy.Get(), req.AutoPreview, switched.AutoDeploy, &switched.AutoPreview) {
		switched = edit()
	}
	printSwitchedSource("Container", container.Name, source)
	if switchSourceDeploy {
		deploySwitchedService(client, envId, container.Id, "Container", container.Name, func() error {
			if source.git == nil {
				return utils.DeployContainers(client, envId, []*qovery.ContainerResponse{switched}, "")
			}
			commitId, err := utils.ResolveLatestContainerCommit(client, switched.Id, switched.Name)
			if err != nil {
				return err
			}
			return utils.DeployContainersAtCommit(client, []*qovery.ContainerResponse{switched}, commitId)
		})
	}
}

func switchJobSource(client *qovery.APIClient, organizationId string, envId string, triggers switchedTriggers, kind string, name string, listJobs func(string, *qovery.APIClient) ([]qovery.JobResponse, error)) {
	jobs, err := listJobs(envId, client)
	checkError(err)
	job := utils.FindByJobName(jobs, name)
	if job == nil {
		command := strings.ToLower(kind)
		utils.PrintlnError(fmt.Errorf("%s %s not found", command, name))
		utils.PrintlnInfo(fmt.Sprintf("You can list all %ss with: qovery %s list", command, command))
		os.Exit(1)
	}

	var storedProvider *qovery.GitProviderEnum
	var storedToken qovery.NullableString
	if docker := utils.GetJobDocker(job); docker != nil && docker.GitRepository != nil {
		storedProvider, storedToken = &docker.GitRepository.Provider, docker.GitRepository.GitTokenId
	}
	source := newSwitchedSource(client, organizationId, storedProvider, storedToken)

	jobId := utils.GetJobId(job)
	req := jobSwitchRequest(job, source, triggers)
	edit := func() *qovery.JobResponse {
		switched, _, err := client.JobMainCallsAPI.EditJob(context.Background(), jobId).JobRequest(req).Execute()
		checkError(utils.WithAPIErrorDetail(err))
		return switched
	}
	switched := edit()
	if autoDeploy, autoPreview := jobTriggers(switched); triggersReset(req.AutoDeploy.Get(), req.AutoPreview, autoDeploy, autoPreview) {
		switched = edit()
	}
	printSwitchedSource(kind, name, source)
	if switchSourceDeploy {
		deploySwitchedService(client, envId, jobId, kind, name, func() error {
			return utils.DeployJobs(client, envId, []*qovery.JobResponse{switched}, source.switchedCommit(), "")
		})
	}
}

func jobTriggers(job *qovery.JobResponse) (*bool, *bool) {
	if cronjob := job.CronJobResponse; cronjob != nil {
		return cronjob.AutoDeploy, &cronjob.AutoPreview
	}
	if lifecycle := job.LifecycleJobResponse; lifecycle != nil {
		return lifecycle.AutoDeploy, &lifecycle.AutoPreview
	}
	return nil, nil
}

func init() {
	serviceCmd.AddCommand(serviceSwitchSourceCmd)
	serviceSwitchSourceCmd.Flags().StringVarP(&organizationName, "organization", "", "", "Organization Name")
	serviceSwitchSourceCmd.Flags().StringVarP(&projectName, "project", "", "", "Project Name")
	serviceSwitchSourceCmd.Flags().StringVarP(&environmentName, "environment", "", "", "Environment Name")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceApplication, "application", "", "", "Name of the application to switch")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceContainer, "container", "", "", "Name of the container to switch")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceCronjob, "cronjob", "", "", "Name of the cronjob to switch")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceLifecycle, "lifecycle", "", "", "Name of the lifecycle job to switch")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceImageRegistry, "image-registry", "", "", "Name or id of the container registry of the image")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceImageName, "image-name", "", "", "Image name")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceImageTag, "image-tag", "", "", "Image tag")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceGitRepository, "git-repository", "", "", "Git repository URL")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceGitBranch, "git-branch", "", "", "Git branch (default: the repository's default branch)")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceGitRootPath, "git-root-path", "", "/", "Root path of the service in the Git repository")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceDockerfilePath, "dockerfile-path", "", "Dockerfile", "Path of the Dockerfile from the root path")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceGitProvider, "git-provider", "", "", "Git provider: GITHUB, GITLAB or BITBUCKET (default: from the repository host, or the provider the service already uses)")
	serviceSwitchSourceCmd.Flags().StringVarP(&switchSourceGitTokenId, "git-token-id", "", "", "Id of the Qovery Git token to read the repository (default: the token the service already uses)")
	serviceSwitchSourceCmd.Flags().BoolVarP(&switchSourceAutoDeploy, "auto-deploy", "", false, "Deploy on every push to the branch, or on a new image tag; not available for an application on an image (default: the value the service already has, off for an application switched to an image)")
	serviceSwitchSourceCmd.Flags().BoolVarP(&switchSourceAutoPreview, "auto-preview", "", false, "Add the service to pull-request preview environments; previews build pull-request code with the environment's secrets (default: the value the service already has)")
	serviceSwitchSourceCmd.Flags().BoolVarP(&switchSourceDeploy, "deploy", "", false, "Deploy the service with its new source")
	serviceSwitchSourceCmd.Flags().BoolVarP(&watchFlag, "watch", "w", false, "Watch the deployment until it ends (with --deploy)")
}
