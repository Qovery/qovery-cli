package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/qovery/qovery-client-go"

	"github.com/qovery/qovery-cli/utils"
)

const jobJsonFields = `"id":"job-1","created_at":"2026-11-18T10:00:00Z","environment":{"id":"env-1"},` +
	`"maximum_cpu":4000,"maximum_memory":8192,"maximum_gpu":0,"cpu":500,"memory":512,"gpu":0,"auto_preview":true,` +
	`"auto_deploy":true,"healthchecks":{},"icon_uri":"app://qovery-console/job","service_type":"JOB"`

const gitJobSourceJson = `{"docker":{"git_repository":{"provider":"GITLAB","owner":"acme","url":"https://gitlab.acme.dev/acme/jobs.git",` +
	`"name":"acme/jobs","branch":"main","root_path":"/","git_token_id":"token-1"},"dockerfile_path":"Dockerfile"}}`

func switchedImage() switchedSource {
	return switchedSource{
		registry:  &qovery.ContainerRegistryResponse{Id: "registry-1", Name: qovery.PtrString("docker-hub")},
		imageName: "acme/web",
		tag:       "1.4.2",
	}
}

func switchedGit(branch *string) switchedSource {
	return switchedSource{git: &qovery.ContainerGitRepositorySourceRequest{
		Url:            "https://github.com/acme/web",
		Branch:         branch,
		RootPath:       qovery.PtrString("/"),
		Provider:       qovery.GITPROVIDERENUM_GITHUB,
		DockerfilePath: "Dockerfile",
	}}
}

func jobFromJson(t *testing.T, jobType string, source string, schedule string) *qovery.JobResponse {
	t.Helper()
	var job qovery.JobResponse
	body := `{` + jobJsonFields + `,"name":"nightly","job_type":"` + jobType + `","source":` + source + `,"schedule":` + schedule + `}`
	if err := json.Unmarshal([]byte(body), &job); err != nil {
		t.Fatalf("cannot decode job: %v", err)
	}
	return &job
}

func assertNotSent(t *testing.T, body map[string]interface{}, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, sent := body[key]; sent {
			t.Errorf("expected no %s, got %v", key, body[key])
		}
	}
}

func TestServiceSwitchSourceRefusesInvalidFlags(t *testing.T) {
	cases := []struct {
		name     string
		flags    map[string]string
		expected string
	}{
		{"no service", map[string]string{"git-repository": "https://github.com/acme/web"},
			"name the service to switch with one of --application, --container, --cronjob or --lifecycle"},
		{"two services", map[string]string{"application": "web", "container": "web", "git-repository": "https://github.com/acme/web"},
			"use only one of --application, --container, --cronjob or --lifecycle"},
		{"image and Git flags", map[string]string{"application": "web", "image-tag": "1.4.2", "git-repository": "https://github.com/acme/web"},
			"use either the image flags (--image-registry, --image-name, --image-tag) or the Git flags (--git-repository, --git-branch, --git-root-path, --dockerfile-path, --git-provider, --git-token-id), not both"},
		{"no source", map[string]string{"application": "web"},
			"give the new source: --image-registry, --image-name and --image-tag, or --git-repository"},
		{"incomplete image", map[string]string{"container": "api", "image-name": "acme/api"},
			"--image-registry, --image-name and --image-tag are all required to switch to an image"},
		{"Git flag without repository", map[string]string{"cronjob": "nightly", "git-branch": "main"},
			"--git-repository is required to switch to Git"},
		{"unknown Git provider", map[string]string{"application": "web", "git-repository": "https://github.com/acme/web", "git-provider": "GITEA"},
			"--git-provider must be GITHUB, GITLAB or BITBUCKET"},
		{"empty image tag", map[string]string{"container": "api", "image-registry": "docker-hub", "image-name": "acme/api", "image-tag": ""},
			"--image-registry, --image-name and --image-tag are all required to switch to an image"},
		{"empty Git repository", map[string]string{"application": "web", "git-repository": "", "git-provider": "GITHUB"},
			"--git-repository is required to switch to Git"},
		{"watch without deploy", map[string]string{"lifecycle": "migrate", "git-repository": "https://github.com/acme/web", "watch": "true"},
			"--watch only applies with --deploy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for name, value := range c.flags {
				setFlagForTest(t, serviceSwitchSourceCmd, name, value)
			}
			err := validateSwitchSourceFlags(serviceSwitchSourceCmd, nil)
			if err == nil || err.Error() != c.expected {
				t.Fatalf("expected %q, got %v", c.expected, err)
			}
		})
	}
}

func TestServiceSwitchSourceAcceptsOneServiceAndOneSource(t *testing.T) {
	for name, flags := range map[string]map[string]string{
		"image":               {"application": "web", "image-registry": "docker-hub", "image-name": "acme/web", "image-tag": "1.4.2"},
		"Git":                 {"container": "api", "git-repository": "https://github.com/acme/api", "deploy": "true", "watch": "true"},
		"Git on another host": {"cronjob": "nightly", "git-repository": "https://git.acme.dev/acme/jobs", "git-provider": "GITLAB", "git-token-id": "token-2"},
		"custom host without provider, read from the service later": {"application": "web", "git-repository": "https://git.acme.dev/acme/web"},
	} {
		t.Run(name, func(t *testing.T) {
			for flag, value := range flags {
				setFlagForTest(t, serviceSwitchSourceCmd, flag, value)
			}
			if err := validateSwitchSourceFlags(serviceSwitchSourceCmd, nil); err != nil {
				t.Fatalf("expected the flags to be accepted, got %v", err)
			}
		})
	}
}

func TestServiceSwitchSourceRefusesAValueAfterATriggerFlag(t *testing.T) {
	setFlagForTest(t, serviceSwitchSourceCmd, "lifecycle", "migrate")
	setFlagForTest(t, serviceSwitchSourceCmd, "git-repository", "https://github.com/acme/web")
	if err := validateSwitchSourceFlags(serviceSwitchSourceCmd, []string{"false"}); err != nil {
		t.Fatalf("expected an argument to stay accepted without a trigger flag, got %v", err)
	}

	setFlagForTest(t, serviceSwitchSourceCmd, "auto-preview", "true")
	expected := "unexpected argument false: give a trigger its value with =, as in --auto-deploy=false or --auto-preview=true"
	if err := validateSwitchSourceFlags(serviceSwitchSourceCmd, []string{"false"}); err == nil || err.Error() != expected {
		t.Fatalf("expected %q, got %v", expected, err)
	}
	if err := validateSwitchSourceFlags(serviceSwitchSourceCmd, nil); err != nil {
		t.Fatalf("expected a trigger flag without an argument to be accepted, got %v", err)
	}
}

func TestServiceSwitchSourceRefusesAutoDeployOnAnApplicationSwitchedToAnImage(t *testing.T) {
	image := map[string]string{"image-registry": "docker-hub", "image-name": "acme/web", "image-tag": "1.4.2"}
	git := map[string]string{"git-repository": "https://github.com/acme/web"}
	refused := "an application running a registry image cannot have auto-deploy on: deploy a new tag from your CI instead (qovery application deploy --tag)"
	cases := []struct {
		name       string
		service    string
		source     map[string]string
		autoDeploy string
		expected   string
	}{
		{"application to image with auto-deploy on", "application", image, "true", refused},
		{"application to image with auto-deploy off", "application", image, "false", ""},
		{"application to image without auto-deploy", "application", image, "", ""},
		{"application to Git with auto-deploy on", "application", git, "true", ""},
		{"container to image with auto-deploy on", "container", image, "true", ""},
		{"cronjob to image with auto-deploy on", "cronjob", image, "true", ""},
		{"lifecycle to image with auto-deploy on", "lifecycle", image, "true", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setFlagForTest(t, serviceSwitchSourceCmd, c.service, "web")
			for flag, value := range c.source {
				setFlagForTest(t, serviceSwitchSourceCmd, flag, value)
			}
			if c.autoDeploy != "" {
				setFlagForTest(t, serviceSwitchSourceCmd, "auto-deploy", c.autoDeploy)
			}

			err := validateSwitchSourceFlags(serviceSwitchSourceCmd, nil)
			if c.expected == "" && err != nil {
				t.Fatalf("expected the flags to be accepted, got %v", err)
			}
			if c.expected != "" && (err == nil || err.Error() != c.expected) {
				t.Fatalf("expected %q, got %v", c.expected, err)
			}
		})
	}
}

func TestServiceSwitchSourceApplicationToImageKeepsTheOtherFields(t *testing.T) {
	application := gitApplication()
	application.Cpu = utils.Int32(750)
	application.DockerfilePath = *qovery.NewNullableString(qovery.PtrString("Dockerfile"))
	application.AutoDeploy = utils.Bool(true)
	application.AutoPreview = utils.Bool(true)
	application.Gpu = utils.Int32(1)
	application.CpuArchitecture = *qovery.NewNullableCpuArchitectureEnum(qovery.CPUARCHITECTUREENUM_ARM64.Ptr())
	application.IconUri = "app://qovery-console/node"

	req, err := applicationSwitchRequest(application, switchedImage(), switchedTriggers{})
	if err != nil {
		t.Fatal(err)
	}

	body := requestBody(t, req)
	image := body["source"].(map[string]interface{})["image"].(map[string]interface{})
	if image["registry_id"] != "registry-1" || image["image_name"] != "acme/web" || image["tag"] != "1.4.2" {
		t.Fatalf("expected the new image in source, got %v", body["source"])
	}
	if body["name"] != "api" || body["cpu"] != float64(750) || body["gpu"] != float64(1) || body["icon_uri"] != "app://qovery-console/node" {
		t.Fatalf("expected the stored name, cpu, gpu and icon, got %v", body)
	}
	if body["auto_deploy"] != false || body["auto_preview"] != true || body["cpu_architecture"] != "ARM64" {
		t.Fatalf("expected auto_deploy false, the stored auto_preview and cpu_architecture, got %v", body)
	}
	assertNotSent(t, body, "git_repository", "dockerfile_path")
}

func TestServiceSwitchSourceContainerToGitKeepsTheOtherFields(t *testing.T) {
	container := containerWithSource(t, "container-image", "api", imageContainerSourceJson)
	container.Cpu = 750
	container.Gpu = 1
	container.AutoDeploy = utils.Bool(true)

	body := requestBody(t, containerSwitchRequest(container, switchedGit(qovery.PtrString("main")), switchedTriggers{}))
	repository := body["source"].(map[string]interface{})["git_repository"].(map[string]interface{})
	if repository["url"] != "https://github.com/acme/web" || repository["branch"] != "main" || repository["root_path"] != "/" ||
		repository["provider"] != "GITHUB" || repository["dockerfile_path"] != "Dockerfile" {
		t.Fatalf("expected the new repository in source, got %v", repository)
	}
	if body["name"] != "api" || body["cpu"] != float64(750) || body["gpu"] != float64(1) {
		t.Fatalf("expected the stored name, cpu and gpu, got %v", body)
	}
	if body["auto_deploy"] != true || body["auto_preview"] != false {
		t.Fatalf("expected the stored auto_deploy and auto_preview, got %v", body)
	}
	assertNotSent(t, body, "registry_id", "image_name", "tag", "icon_uri", "cpu_architecture")
}

func TestServiceSwitchSourceCronjobToImageKeepsItsSchedule(t *testing.T) {
	cronjob := jobFromJson(t, "CRON", gitJobSourceJson, `{"cronjob":{"scheduled_at":"0 3 * * *","timezone":"Europe/Paris","arguments":["run"]}}`)

	body := requestBody(t, jobSwitchRequest(cronjob, switchedImage(), switchedTriggers{}))
	source := body["source"].(map[string]interface{})
	image := source["image"].(map[string]interface{})
	if image["registry_id"] != "registry-1" || image["image_name"] != "acme/web" || image["tag"] != "1.4.2" {
		t.Fatalf("expected the new image in source, got %v", source)
	}
	assertNotSent(t, source, "docker")
	schedule := body["schedule"].(map[string]interface{})["cronjob"].(map[string]interface{})
	if schedule["scheduled_at"] != "0 3 * * *" || schedule["timezone"] != "Europe/Paris" || body["name"] != "nightly" ||
		body["cpu"] != float64(500) || body["icon_uri"] != "app://qovery-console/job" {
		t.Fatalf("expected the stored schedule with its timezone, name, cpu and icon, got %v", body)
	}
	if body["auto_deploy"] != true || body["auto_preview"] != true {
		t.Fatalf("expected the stored auto_deploy and auto_preview, got %v", body)
	}
}

func TestServiceSwitchSourceLifecycleToGit(t *testing.T) {
	imageSource := `{"image":{"image_name":"acme/migrate","tag":"1","registry_id":"registry-1","registry":{"id":"registry-1","name":"docker-hub","url":"https://docker.io","kind":"DOCKER_HUB"}}}`
	lifecycle := jobFromJson(t, "LIFECYCLE", imageSource, `{"on_start":{"arguments":["migrate"]},"lifecycle_type":"GENERIC"}`)

	body := requestBody(t, jobSwitchRequest(lifecycle, switchedGit(nil), switchedTriggers{}))
	source := body["source"].(map[string]interface{})
	docker := source["docker"].(map[string]interface{})
	repository := docker["git_repository"].(map[string]interface{})
	if repository["url"] != "https://github.com/acme/web" || repository["provider"] != "GITHUB" || docker["dockerfile_path"] != "Dockerfile" {
		t.Fatalf("expected the new repository in source, got %v", docker)
	}
	assertNotSent(t, repository, "branch")
	assertNotSent(t, source, "image")
	if _, kept := body["schedule"].(map[string]interface{})["on_start"]; !kept {
		t.Fatalf("expected the stored lifecycle schedule, got %v", body["schedule"])
	}
}

func TestServiceSwitchSourceGitProvider(t *testing.T) {
	gitlab := qovery.GITPROVIDERENUM_GITLAB
	storedToken := *qovery.NewNullableString(qovery.PtrString("token-1"))
	cases := []struct {
		name             string
		url              string
		flagProvider     string
		flagTokenId      string
		storedProvider   *qovery.GitProviderEnum
		expectedProvider qovery.GitProviderEnum
		expectedToken    *string
	}{
		{"image service to GitHub", "https://github.com/acme/web", "", "", nil, qovery.GITPROVIDERENUM_GITHUB, nil},
		{"image service to Bitbucket", "https://bitbucket.org/acme/web.git", "", "", nil, qovery.GITPROVIDERENUM_BITBUCKET, nil},
		{"image service with provider and token flags", "https://git.acme.dev/acme/web", "GITLAB", "token-2", nil, gitlab, qovery.PtrString("token-2")},
		{"GitLab service to a github.com repository drops its token", "https://github.com/acme/web", "", "", &gitlab, qovery.GITPROVIDERENUM_GITHUB, nil},
		{"GitLab service to a gitlab.com repository keeps its token", "https://gitlab.com/acme/web", "", "", &gitlab, gitlab, qovery.PtrString("token-1")},
		{"Git service on a custom host keeps its provider and token", "https://git.acme.dev/acme/web", "", "", &gitlab, gitlab, qovery.PtrString("token-1")},
		{"--git-provider wins over the host", "https://github.com/acme/web", "GITLAB", "", &gitlab, gitlab, qovery.PtrString("token-1")},
		{"--git-token-id replaces the stored token", "https://gitlab.com/acme/web", "", "token-2", &gitlab, gitlab, qovery.PtrString("token-2")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider, token, err := switchedGitProvider(c.url, c.flagProvider, c.flagTokenId, c.storedProvider, storedToken)
			if err != nil {
				t.Fatal(err)
			}
			if provider != c.expectedProvider || (token.Get() == nil) != (c.expectedToken == nil) ||
				(c.expectedToken != nil && *token.Get() != *c.expectedToken) {
				t.Fatalf("expected %s with token %v, got %s with token %v", c.expectedProvider, c.expectedToken, provider, token.Get())
			}
		})
	}

	_, _, err := switchedGitProvider("https://git.acme.dev/acme/web", "", "", nil, qovery.NullableString{})
	expected := "cannot tell the Git provider of https://git.acme.dev/acme/web: pass --git-provider GITHUB, GITLAB or BITBUCKET"
	if err == nil || err.Error() != expected {
		t.Fatalf("expected %q for an image service on a custom host, got %v", expected, err)
	}
}

func TestServiceSwitchSourceFindsRegistryByNameOrId(t *testing.T) {
	client, requests := newRecordingQoveryClientRespondingWith(t, http.StatusOK,
		`{"results":[{"id":"registry-1","created_at":"2026-11-18T10:00:00Z","name":"docker-hub","kind":"DOCKER_HUB"}]}`)

	for _, nameOrId := range []string{"docker-hub", "registry-1"} {
		if registry := findContainerRegistry(client, "org-1", nameOrId); registry == nil || registry.Id != "registry-1" {
			t.Errorf("expected registry-1 for %s, got %v", nameOrId, registry)
		}
	}
	if registry := findContainerRegistry(client, "org-1", "nope"); registry != nil {
		t.Errorf("expected no registry, got %v", registry)
	}
	if (*requests)[0].path != "/organization/org-1/containerRegistry" {
		t.Fatalf("expected the registries of org-1, got %v", *requests)
	}
}

func TestServiceSwitchSourceLabel(t *testing.T) {
	for expected, source := range map[string]switchedSource{
		"the image acme/web:1.4.2 from registry docker-hub":  switchedImage(),
		"Git https://github.com/acme/web":                    switchedGit(nil),
		"Git https://github.com/acme/web (branch feature/x)": switchedGit(qovery.PtrString("feature/x")),
	} {
		if source.label() != expected {
			t.Errorf("expected %q, got %q", expected, source.label())
		}
	}
}

func TestServiceSwitchSourceSendsTheStoredTriggers(t *testing.T) {
	gitApp, imageApp := gitApplication(), applicationWithoutGitRepository()
	gitApp.AutoDeploy, gitApp.AutoPreview = utils.Bool(true), utils.Bool(true)
	imageApp.AutoDeploy, imageApp.AutoPreview = utils.Bool(false), utils.Bool(true)
	gitContainer := containerWithSource(t, "container-git", "api", gitContainerSourceJson)
	imageContainer := containerWithSource(t, "container-image", "api", imageContainerSourceJson)
	gitContainer.AutoDeploy, gitContainer.AutoPreview = utils.Bool(true), false
	imageContainer.AutoDeploy, imageContainer.AutoPreview = utils.Bool(true), true
	imageJobSource := `{"image":{"image_name":"acme/jobs","tag":"1","registry_id":"registry-1","registry":{"id":"registry-1","name":"docker-hub","url":"https://docker.io","kind":"DOCKER_HUB"}}}`
	cronSchedule := `{"cronjob":{"scheduled_at":"0 3 * * *","timezone":"Etc/UTC"}}`
	lifecycleSchedule := `{"on_start":{"arguments":["migrate"]}}`

	cases := []struct {
		name                    string
		request                 func() (interface{}, error)
		autoDeploy, autoPreview interface{}
	}{
		{"application Git to image", func() (interface{}, error) {
			return applicationSwitchRequest(gitApp, switchedImage(), switchedTriggers{})
		}, false, true},
		{"application image to Git", func() (interface{}, error) {
			return applicationSwitchRequest(imageApp, switchedGit(nil), switchedTriggers{})
		}, false, true},
		{"application Git to another repository", func() (interface{}, error) {
			return applicationSwitchRequest(gitApp, switchedGit(nil), switchedTriggers{})
		}, true, true},
		{"container Git to image", func() (interface{}, error) {
			return containerSwitchRequest(gitContainer, switchedImage(), switchedTriggers{}), nil
		}, true, false},
		{"container image to Git", func() (interface{}, error) {
			return containerSwitchRequest(imageContainer, switchedGit(nil), switchedTriggers{}), nil
		}, true, true},
		{"container Git to another repository", func() (interface{}, error) {
			return containerSwitchRequest(gitContainer, switchedGit(nil), switchedTriggers{}), nil
		}, true, false},
		{"cronjob Git to image", func() (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "CRON", gitJobSourceJson, cronSchedule), switchedImage(), switchedTriggers{}), nil
		}, true, true},
		{"cronjob image to Git", func() (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "CRON", imageJobSource, cronSchedule), switchedGit(nil), switchedTriggers{}), nil
		}, true, true},
		{"lifecycle Git to another repository", func() (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "LIFECYCLE", gitJobSourceJson, lifecycleSchedule), switchedGit(nil), switchedTriggers{}), nil
		}, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, err := c.request()
			if err != nil {
				t.Fatal(err)
			}
			body := requestBody(t, req)
			if body["auto_deploy"] != c.autoDeploy || body["auto_preview"] != c.autoPreview {
				t.Fatalf("expected auto_deploy %v and auto_preview %v, got %v and %v", c.autoDeploy, c.autoPreview, body["auto_deploy"], body["auto_preview"])
			}
		})
	}
}

func TestServiceSwitchSourceEditsAgainWhenATriggerWasReset(t *testing.T) {
	yes, no := utils.Bool(true), utils.Bool(false)
	if !triggersReset(yes, yes, yes, no) || !triggersReset(no, nil, nil, nil) {
		t.Fatal("expected a trigger answered differently, or not answered, to call for a second edit")
	}
	if triggersReset(yes, no, yes, no) || triggersReset(nil, nil, no, yes) {
		t.Fatal("expected triggers answered as sent, or not sent, to need no second edit")
	}
}

func TestServiceSwitchSourceReadsTheTriggerFlags(t *testing.T) {
	if triggers := newSwitchedTriggers(serviceSwitchSourceCmd); triggers.autoDeploy != nil || triggers.autoPreview != nil {
		t.Fatalf("expected no trigger without the flags, got %+v", triggers)
	}

	setFlagForTest(t, serviceSwitchSourceCmd, "auto-deploy", "false")
	triggers := newSwitchedTriggers(serviceSwitchSourceCmd)
	if triggers.autoDeploy == nil || *triggers.autoDeploy || triggers.autoPreview != nil {
		t.Fatalf("expected auto-deploy given as false and auto-preview not given, got %+v", triggers)
	}

	setFlagForTest(t, serviceSwitchSourceCmd, "auto-preview", "true")
	triggers = newSwitchedTriggers(serviceSwitchSourceCmd)
	if triggers.autoDeploy == nil || *triggers.autoDeploy || triggers.autoPreview == nil || !*triggers.autoPreview {
		t.Fatalf("expected auto-deploy given as false and auto-preview given as true, got %+v", triggers)
	}
}

func TestServiceSwitchSourceSendsTheGivenTriggers(t *testing.T) {
	gitApp, imageApp := gitApplication(), applicationWithoutGitRepository()
	gitApp.AutoDeploy, gitApp.AutoPreview = utils.Bool(true), utils.Bool(true)
	imageApp.AutoDeploy, imageApp.AutoPreview = utils.Bool(false), utils.Bool(false)
	gitContainer := containerWithSource(t, "container-git", "api", gitContainerSourceJson)
	imageContainer := containerWithSource(t, "container-image", "api", imageContainerSourceJson)
	gitContainer.AutoDeploy, gitContainer.AutoPreview = utils.Bool(true), false
	imageContainer.AutoDeploy, imageContainer.AutoPreview = utils.Bool(false), true
	imageJobSource := `{"image":{"image_name":"acme/jobs","tag":"1","registry_id":"registry-1","registry":{"id":"registry-1","name":"docker-hub","url":"https://docker.io","kind":"DOCKER_HUB"}}}`
	cronSchedule := `{"cronjob":{"scheduled_at":"0 3 * * *","timezone":"Etc/UTC"}}`
	lifecycleSchedule := `{"on_start":{"arguments":["migrate"]}}`

	requests := map[string]func(switchedTriggers) (interface{}, error){
		"application Git to image": func(triggers switchedTriggers) (interface{}, error) {
			return applicationSwitchRequest(gitApp, switchedImage(), triggers)
		},
		"application image to Git": func(triggers switchedTriggers) (interface{}, error) {
			return applicationSwitchRequest(imageApp, switchedGit(nil), triggers)
		},
		"container Git to image": func(triggers switchedTriggers) (interface{}, error) {
			return containerSwitchRequest(gitContainer, switchedImage(), triggers), nil
		},
		"container image to Git": func(triggers switchedTriggers) (interface{}, error) {
			return containerSwitchRequest(imageContainer, switchedGit(nil), triggers), nil
		},
		"cronjob Git to image": func(triggers switchedTriggers) (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "CRON", gitJobSourceJson, cronSchedule), switchedImage(), triggers), nil
		},
		"cronjob image to Git": func(triggers switchedTriggers) (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "CRON", imageJobSource, cronSchedule), switchedGit(nil), triggers), nil
		},
		"lifecycle Git to image": func(triggers switchedTriggers) (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "LIFECYCLE", gitJobSourceJson, lifecycleSchedule), switchedImage(), triggers), nil
		},
		"lifecycle image to Git": func(triggers switchedTriggers) (interface{}, error) {
			return jobSwitchRequest(jobFromJson(t, "LIFECYCLE", imageJobSource, lifecycleSchedule), switchedGit(nil), triggers), nil
		},
	}
	yes, no := utils.Bool(true), utils.Bool(false)
	given := map[string]switchedTriggers{
		"auto-deploy on":                   {autoDeploy: yes},
		"auto-deploy off":                  {autoDeploy: no},
		"auto-preview on":                  {autoPreview: yes},
		"auto-preview off":                 {autoPreview: no},
		"auto-deploy on, auto-preview off": {autoDeploy: yes, autoPreview: no},
		"auto-deploy off, auto-preview on": {autoDeploy: no, autoPreview: yes},
		"auto-deploy and auto-preview on":  {autoDeploy: yes, autoPreview: yes},
		"auto-deploy and auto-preview off": {autoDeploy: no, autoPreview: no},
	}
	for name, request := range requests {
		for flags, triggers := range given {
			t.Run(name+" with "+flags, func(t *testing.T) {
				stored, err := request(switchedTriggers{})
				if err != nil {
					t.Fatal(err)
				}
				req, err := request(triggers)
				if err != nil {
					t.Fatal(err)
				}

				expected := requestBody(t, stored)
				if triggers.autoDeploy != nil {
					expected["auto_deploy"] = *triggers.autoDeploy
				}
				if triggers.autoPreview != nil {
					expected["auto_preview"] = *triggers.autoPreview
				}
				if body := requestBody(t, req); !reflect.DeepEqual(body, expected) {
					t.Fatalf("expected the request without the flags but for the given triggers %v, got %v", expected, body)
				}
			})
		}
	}
}

func TestServiceSwitchSourceEditsAgainWhenAGivenTriggerWasNotApplied(t *testing.T) {
	container := containerWithSource(t, "container-git", "api", gitContainerSourceJson)
	container.AutoDeploy, container.AutoPreview = utils.Bool(true), false
	req := containerSwitchRequest(container, switchedImage(), switchedTriggers{autoDeploy: utils.Bool(false), autoPreview: utils.Bool(true)})

	if !triggersReset(req.AutoDeploy.Get(), req.AutoPreview, container.AutoDeploy, &container.AutoPreview) {
		t.Fatal("expected the stored triggers answered instead of the given ones to call for a second edit")
	}
	if triggersReset(req.AutoDeploy.Get(), req.AutoPreview, utils.Bool(false), utils.Bool(true)) {
		t.Fatal("expected the given triggers answered as sent to need no second edit")
	}
}

func TestServiceSwitchSourceContainerKeepsItsPorts(t *testing.T) {
	container := containerWithSource(t, "container-image", "api", imageContainerSourceJson)
	container.Ports = []qovery.ServicePort{{
		Id: "port-1", Name: qovery.PtrString("p80"), InternalPort: 80, ExternalPort: utils.Int32(443), PubliclyAccessible: true,
		IsDefault: utils.Bool(true), Protocol: qovery.PORTPROTOCOLENUM_HTTP, PublicPath: qovery.PtrString("/api"), PublicPathRewrite: qovery.PtrString("/"),
	}}

	ports := requestBody(t, containerSwitchRequest(container, switchedGit(nil), switchedTriggers{}))["ports"].([]interface{})
	expected := map[string]interface{}{"id": "port-1", "name": "p80", "internal_port": float64(80), "external_port": float64(443),
		"publicly_accessible": true, "is_default": true, "protocol": "HTTP", "public_path": "/api", "public_path_rewrite": "/"}
	if len(ports) != 1 || fmt.Sprint(ports[0]) != fmt.Sprint(expected) {
		t.Fatalf("expected the stored port with its id and public path, got %v", ports)
	}
}

func TestServiceSwitchSourceApplicationKeepsItsPortIds(t *testing.T) {
	application := gitApplication()
	application.Ports = []qovery.ServicePort{{Id: "port-1", InternalPort: 80, Protocol: qovery.PORTPROTOCOLENUM_HTTP, PublicPath: qovery.PtrString("/api")}}

	req, err := applicationSwitchRequest(application, switchedImage(), switchedTriggers{})
	if err != nil {
		t.Fatal(err)
	}
	port := requestBody(t, req)["ports"].([]interface{})[0].(map[string]interface{})
	if port["id"] != "port-1" || port["public_path"] != "/api" {
		t.Fatalf("expected the stored port id and public path, got %v", port)
	}
}

func TestServiceSwitchSourceKeepsTheCpuArchitecture(t *testing.T) {
	container := containerWithSource(t, "container-image", "api", imageContainerSourceJson)
	container.CpuArchitecture = *qovery.NewNullableCpuArchitectureEnum(qovery.CPUARCHITECTUREENUM_ARM64.Ptr())
	armJob := func(jobType string, source string, schedule string) *qovery.JobResponse {
		var job qovery.JobResponse
		body := `{` + jobJsonFields + `,"cpu_architecture":"ARM64","name":"nightly","job_type":"` + jobType + `","source":` + source + `,"schedule":` + schedule + `}`
		if err := json.Unmarshal([]byte(body), &job); err != nil {
			t.Fatalf("cannot decode job: %v", err)
		}
		return &job
	}

	for name, req := range map[string]interface{}{
		"container": containerSwitchRequest(container, switchedGit(nil), switchedTriggers{}),
		"cronjob":   jobSwitchRequest(armJob("CRON", gitJobSourceJson, `{"cronjob":{"scheduled_at":"0 3 * * *","timezone":"Etc/UTC"}}`), switchedImage(), switchedTriggers{}),
		"lifecycle": jobSwitchRequest(armJob("LIFECYCLE", gitJobSourceJson, `{"on_start":{"arguments":["migrate"]}}`), switchedImage(), switchedTriggers{}),
	} {
		if architecture := requestBody(t, req)["cpu_architecture"]; architecture != "ARM64" {
			t.Errorf("expected the stored cpu_architecture of the %s, got %v", name, architecture)
		}
	}
}
