#!/usr/bin/env python3
"""Generates parity/scenarios/environment.json.

Usage: python3 parity/generators/environment.py [OUTPUT.json]   (default output next to the scenarios, from any working directory;
an explicit OUTPUT.json is relative to the current working directory)
"""
import os
import sys

PARITY = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))  # rust/parity
RUST = os.path.dirname(PARITY)
import json

OUT = sys.argv[1] if len(sys.argv) > 1 else os.path.join(PARITY, "scenarios", "environment.json")

def git_containers_fixture():
    """The default container list plus a Git container (source.git_repository)."""
    default = json.load(open(os.path.join(PARITY, "fixtures", "default.json")))
    route = next(f for f in default if f.get("path") == "/environment/env-1/container")
    image = route["body"]["results"][0]
    git = dict(image, id="cont-g", name="git-container", image_name="qovery-built", tag="abc123",
               source={"git_repository": {"provider": "GITHUB", "owner": "acme", "url": "https://github.com/acme/app.git",
                                          "name": "acme/app", "branch": "main", "dockerfile_path": "Dockerfile"}})
    return {"method": "GET", "path": "/environment/env-1/container", "status": 200, "body": {"results": [image, git]}}


GIT_CONTAINERS = git_containers_fixture()

def status(id_, state):
    return {"id": id_, "state": state, "service_deployment_status": "UP_TO_DATE", "is_part_last_deployment": True,
            "status_details": {"action": "DEPLOY", "status": "SUCCESS", "sub_action": "NONE"},
            "deployment_request_id": None, "deployment_requests_count": 0, "last_deployment_date": "2024-06-02T11:30:00Z",
            "execution_id": "exec-" + id_, "steps": None}

def statuses(env_state, last_state=None):
    return {"environment": {"id": "env-1", "state": env_state, "last_deployment_state": last_state or env_state,
                            "last_deployment_date": "2024-06-02T11:30:00Z", "last_deployment_id": "dep-1",
                            "total_deployment_duration_in_seconds": 42},
            "applications": [status("app-1", last_state or env_state)], "containers": [], "jobs": [],
            "databases": [], "helms": [], "terraforms": []}

def statuses_fx(*states):
    return {"method": "GET", "path": "/environment/env-1/statuses",
            "responses": [{"status": 200, "body": statuses(s)} for s in states]}

ENV_STATUS = {"id": "env-1", "state": "DEPLOYING", "last_deployment_state": "DEPLOYING"}
SVC_STATUS = {"id": "app-1", "state": "QUEUED", "service_deployment_status": "UP_TO_DATE", "is_part_last_deployment": True,
              "status_details": {"action": "DEPLOY", "status": "QUEUED", "sub_action": "NONE"},
              "deployment_request_id": None, "deployment_requests_count": 0}
ENVIRONMENT = {"id": "env-1", "created_at": "2024-05-01T10:00:00.123456Z", "updated_at": "2024-06-02T11:30:00Z",
               "name": "my-env", "organization": {"id": "org-1"}, "project": {"id": "proj-1"},
               "cloud_provider": {"provider": "AWS", "cluster": "us-east-2"}, "mode": "DEVELOPMENT",
               "cluster_id": "cluster-1", "cluster_name": "my-cluster"}
CLONED = dict(ENVIRONMENT, id="env-2", name="new-env")
STAGE_RESP = {"id": "stage-9", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "new"}

def L(ts, step, stage, ttype, tname, tid, msg, err=None):
    d = {"type": "info", "timestamp": ts,
         "details": {"organization_id": "org-1", "cluster_id": "cluster-1", "execution_id": "exec-1",
                     "transmitter": {"type": ttype, "name": tname, "id": tid},
                     "stage": {"step": step, "name": stage, "id": None}},
         "error": err, "message": {"safe_message": msg, "full_details": None}}
    return d

ERR_FULL = {"tag": "K8S_CANNOT_APPLY_CONFIG", "user_log_message": "liveness probe failed",
            "hint_message": "check the probe path", "link": "https://hub.qovery.com/docs/probes"}
ERR_MIN = {"tag": "ENV_FAILED", "user_log_message": "deployment failed"}

LOGS = [
    L("2024-06-02T11:00:00.100Z", "PreCheck", None, "Environment", "my-env", "env-1", "pre-check started"),
    L("2024-06-02T11:00:01Z", "Queued", "build-stage", "TaskManager", "tm", "tm-1", "queued"),
    L("2024-06-02T11:00:05Z", "Build", "build-stage", "Application", "my-app", "app-1", "building image"),
    L("2024-06-02T11:00:03Z", "Build", "build-stage", "Environment", "my-env", "env-1", "stage build started"),
    L("2024-06-02T11:00:35.250Z", "Build", "build-stage", "Application", "my-app", "app-1", "image built\nwith 2 layers"),
    L("2024-06-02T11:01:00Z", "Deploy", "deploy-stage", "Application", "my-app", "app-1", "deploying <app> & co"),
    L("2024-06-02T13:02:10.5+02:00", "Deploy", "deploy-stage", "Application", "my-app", "app-1", "deployment failed", ERR_FULL),
    L("2024-06-02T11:01:30Z", "Deploy", "deploy-stage", "Terraform", "S3", "tf-1", "terraform apply"),
    L("2024-06-02T11:01:30Z", "Deploy", "deploy-stage", "Terraform", "S3", "tf-1", "terraform done"),
    L("2024-06-02T11:03:40Z", "Deployed", "deploy-stage", "Environment", "my-env", "env-1", "deployment error", ERR_MIN),
    {"type": "info", "timestamp": "2024-06-02T11:03:41Z", "details": {}, "error": None, "message": None},
]
LOGS_OK = [l for l in LOGS if l["error"] is None]
LOGS_ENV_ONLY = [l for l in LOGS if l["details"].get("transmitter", {}).get("type") in ("Environment", "TaskManager")]

def logs_fx(body, version=None):
    fx = {"method": "GET", "path": "/environment/env-1/logs", "status": 200, "body": body}
    if version:
        fx["query"] = {"version": version}
    return fx

HISTORY = {"page": 1, "page_size": 10, "results": [
    {"id": "dep-1", "created_at": "2024-06-02T11:30:00Z", "updated_at": "2024-06-02T11:31:05.5Z", "status": "DEPLOYED"},
    {"id": "dep-2", "created_at": "2024-06-01T10:00:00.123Z", "updated_at": "2024-06-01T10:12:00Z", "status": "DEPLOYMENT_ERROR"},
    {"id": "dep-3", "created_at": "2024-05-30T08:00:00+02:00", "updated_at": "2024-05-30T08:00:42+02:00", "status": "CANCELED"},
    {"id": "dep-4", "created_at": "2024-05-29T08:00:00Z"},
]}

def dss(id_, sid, stype, skipped):
    return {"id": id_, "created_at": "2024-05-01T10:00:00Z", "service_id": sid, "service_type": stype, "is_skipped": skipped}

STAGES = {"results": [
    {"id": "stage-1", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "first",
     "description": "", "deployment_order": 0,
     "services": [dss("dss-1", "app-1", "APPLICATION", False), dss("dss-2", "db-1", "DATABASE", True)]},
    {"id": "stage-2", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "second",
     "description": "my <stage>", "deployment_order": 1,
     "services": [dss("dss-3", "cont-1", "CONTAINER", False), dss("dss-4", "cron-1", "JOB", False)]},
    {"id": "stage-3", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "empty",
     "deployment_order": 2, "services": []},
    {"id": "stage-4", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "helms",
     "deployment_order": 3, "services": [dss("dss-5", "helm-1", "HELM", True), dss("dss-6", "life-1", "JOB", False)]},
]}

VARS = {"results": [
    {"id": "var-1", "created_at": "2024-05-01T10:00:00.123456Z", "updated_at": "2024-06-02T11:30:00Z", "key": "FOO",
     "value": "bar", "scope": "ENVIRONMENT", "variable_type": "VALUE", "is_secret": False, "owned_by": "QOVERY"},
    {"id": "var-2", "created_at": "2024-05-02T10:00:00Z", "updated_at": "2024-05-02T10:00:00Z", "key": "DB_PASSWORD",
     "value": None, "scope": "ENVIRONMENT", "variable_type": "VALUE", "is_secret": True},
    {"id": "var-3", "created_at": "2024-05-02T10:00:00Z", "updated_at": "2024-05-02T10:00:00Z", "key": "EXT",
     "value": "arn:aws:secret", "scope": "ENVIRONMENT", "variable_type": "VALUE", "is_secret": False,
     "secret_manager_access_id": "sma-1"},
    {"id": "var-4", "created_at": "2024-05-03T10:00:00Z", "updated_at": "2024-05-03T10:00:00Z", "key": "PROJ_VAR",
     "value": "x", "scope": "PROJECT", "variable_type": "VALUE", "is_secret": False},
]}
VAR_RESP = {"id": "var-9", "created_at": "2024-07-01T10:00:00Z", "key": "NEW_KEY", "value": "val", "scope": "ENVIRONMENT",
            "variable_type": "VALUE", "is_secret": False}
CLUSTERS_SM = {"results": [{"id": "cluster-1", "created_at": "2024-05-01T10:00:00.123456Z", "updated_at": "2024-06-02T11:30:00Z",
    "organization": {"id": "org-1"}, "name": "my-cluster", "region": "us-east-2", "cloud_provider": "AWS",
    "kubernetes": "MANAGED", "status": "DEPLOYED", "version": "1.30", "is_default": True, "production": False,
    "instance_type": "t3a.large", "min_running_nodes": 3, "max_running_nodes": 10, "disk_size": 50,
    "secret_manager_accesses": [{"id": "sma-1", "name": "my-sm", "created_at": "2024-05-01T10:00:00Z",
        "updated_at": "2024-05-01T10:00:00Z", "endpoint": {"mode": "AWS_SECRET_MANAGER", "region": "us-east-2"},
        "authentication": {"mode": "AUTOMATICALLY_CONFIGURED"}}]},
    {"id": "cluster-2", "created_at": "2024-05-01T10:00:00Z", "organization": {"id": "org-1"}, "name": "Prod-Cluster",
     "region": "eu-west-3", "cloud_provider": "AWS"}]}
COMMITS = {"results": [
    {"created_at": "2024-06-01T10:00:00Z", "git_commit_id": "old111", "tag": "", "message": "old", "author_name": "me"},
    {"created_at": "2024-06-03T10:00:00Z", "git_commit_id": "new999", "tag": "", "message": "newest commit\nbody", "author_name": "me"}]}

FIXTURES = [
    {"method": "GET", "path": "/environment/env-1/deploymentHistory", "status": 200, "body": HISTORY},
    logs_fx(LOGS),
    {"method": "GET", "path": "/environment/env-1/deploymentStage", "status": 200, "body": STAGES},
    {"method": "POST", "path": "/environment/env-1/deploymentStage", "status": 201, "body": STAGE_RESP},
    {"method": "PUT", "path_regex": "^/deploymentStage/[^/]+/service/[^/]+$", "status": 200, "body": {"results": []}},
    {"method": "PUT", "path_regex": "^/deploymentStage/[^/]+$", "status": 200, "body": STAGE_RESP},
    {"method": "DELETE", "path_regex": "^/deploymentStage/[^/]+$", "status": 204},
    {"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200, "body": ENV_STATUS},
    {"method": "POST", "path": "/environment/env-1/clone", "status": 201, "body": CLONED},
    {"method": "DELETE", "path": "/environment/env-1", "status": 204},
    {"method": "POST", "path": "/environment/env-1/deploy", "status": 202, "body": SVC_STATUS},
    {"method": "POST", "path": "/environment/env-1/service/deploy", "status": 202, "body": ENV_STATUS},
    {"method": "POST", "path": "/environment/env-1/stop", "status": 202, "body": ENV_STATUS},
    {"method": "PUT", "path": "/environment/env-1", "status": 200, "body": ENVIRONMENT},
    {"method": "GET", "path": "/variable", "query": {"parent_id": "env-1", "scope": "ENVIRONMENT"}, "status": 200, "body": VARS},
    {"method": "POST", "path": "/variable", "status": 201, "body": VAR_RESP},
    {"method": "PUT", "path_regex": "^/variable/var-[0-9]+$", "status": 200, "body": VAR_RESP},
    {"method": "DELETE", "path_regex": "^/variable/var-[0-9]+$", "status": 204},
    {"method": "POST", "path_regex": "^/variable/var-[0-9]+/alias$", "status": 201, "body": VAR_RESP},
    {"method": "POST", "path_regex": "^/variable/var-[0-9]+/override$", "status": 201, "body": VAR_RESP},
    {"method": "GET", "path_regex": "^/(application|job|helm)/[^/]+/commit$", "status": 200, "body": COMMITS},
]

def err(method, path, status=500, body=None):
    return {"method": method, "path": path, "status": status, "body": body if body is not None else {"message": "boom"}}

E = "environment"
cases = []
def case(name, args, **kw):
    c = {"name": name, "args": args}
    c.update(kw)
    cases.append(c)

# groups / generic
case("environment (group)", [E])
case("environment unknown sub", [E, "nope"])
case("deployment (group)", [E, "deployment"])
case("env (group)", [E, "env"])
case("env alias (group)", [E, "env", "alias"])
case("env override (group)", [E, "env", "override"])
case("external-secret (group)", [E, "external-secret"])
case("stage (group)", [E, "stage"])

# list
case("list", [E, "list"])
case("list --json", [E, "list", "--json"])
case("list --organization --project", [E, "list", "--organization", "my-org", "--project", "my-project"])
case("list unknown project", [E, "list", "--project", "nope"])
case("list unknown organization", [E, "list", "--organization", "nope", "--project", "my-project"])
case("list empty", [E, "list"], fixtures=[{"method": "GET", "path": "/project/proj-1/environment", "body": {"results": []}}])
case("list --json empty", [E, "list", "--json"], fixtures=[{"method": "GET", "path": "/project/proj-1/environment", "body": {"results": []}}])
case("list api error", [E, "list"], fixtures=[err("GET", "/project/proj-1/environment")])
case("list status api error", [E, "list"], fixtures=[err("GET", "/project/proj-1/environment/status", 403)])
case("list no status", [E, "list"], fixtures=[{"method": "GET", "path": "/project/proj-1/environment/status", "body": {"results": []}}])
case("list no token", [E, "list"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
case("list extra args", [E, "list", "foo"])
case("list unknown flag", [E, "list", "--nope"])

# statuses
case("statuses", [E, "statuses"])
case("statuses --json", [E, "statuses", "--json"])
case("statuses --environment", [E, "statuses", "--environment", "my-env"])
case("statuses unknown environment", [E, "statuses", "--environment", "nope"])
case("statuses api error", [E, "statuses"], fixtures=[err("GET", "/environment/env-1/statuses", 404)])
case("statuses --json nulls", [E, "statuses", "--json"], fixtures=[{"method": "GET", "path": "/environment/env-1/statuses",
    "body": {"environment": {"id": "env-1", "state": "STOPPED", "last_deployment_state": "STOPPED", "last_deployment_date": None,
             "origin": "CLI", "extra_field": 1, "deployment_status": None},
             "applications": [dict(status("app-1", "STOPPED"), last_deployment_date="2024-06-02T11:30:00.500+00:00", execution_id=None)],
             "containers": None, "jobs": [], "databases": [], "helms": [], "terraforms": [], "agentic_workflows": None}}])

# cancel
case("cancel", [E, "cancel"])
case("cancel --force", [E, "cancel", "--force"])
case("cancel api error (silent)", [E, "cancel"], fixtures=[err("POST", "/environment/env-1/cancelDeployment", 400)])
# the EnvironmentStatus response is decoded: Go exits 1 silently when it cannot
case("cancel empty body", [E, "cancel"], fixtures=[{"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200}])
case("cancel syntax error", [E, "cancel"], fixtures=[{"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200,
                                                     "body_raw": "nope", "headers": {"Content-Type": "application/json"}}])
case("cancel text body", [E, "cancel"], fixtures=[{"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200, "body_raw": "x"}])
case("cancel type mismatch", [E, "cancel"], fixtures=[{"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200,
                                                      "body": {"id": 1, "state": "CANCELING", "last_deployment_state": "DEPLOYED"}}])
case("cancel null body", [E, "cancel"], fixtures=[{"method": "POST", "path": "/environment/env-1/cancelDeployment", "status": 200, "body": None}])
case("cancel --watch", [E, "cancel", "-w"], fixtures=[statuses_fx("CANCELING", "CANCELED")])
case("cancel unknown environment", [E, "cancel", "--environment", "nope"])

# clone
case("clone", [E, "clone", "-n", "new-env"])
case("clone all flags", [E, "clone", "-o", "my-org", "-p", "my-project", "-e", "my-env", "-n", "new-env",
                         "-c", "prod-cluster", "-t", "staging", "--apply-deployment-rule", "--target-project", "my-project"])
case("clone unknown cluster and type", [E, "clone", "-n", "new-env", "--cluster", "nope", "--environment-type", "weird"])
case("clone type production", [E, "clone", "-n", "new-env", "-t", "Production"])
case("clone type development", [E, "clone", "-n", "new-env", "-t", "development"])
case("clone unknown target project", [E, "clone", "-n", "new-env", "--target-project", "nope"])
case("clone clusters api error", [E, "clone", "-n", "new-env", "--cluster", "x"], fixtures=[err("GET", "/organization/org-1/cluster")])
case("clone api error", [E, "clone", "-n", "new-env"], fixtures=[err("POST", "/environment/env-1/clone", 400, {"message": "name already used"})])
case("clone payment required", [E, "clone", "-n", "new-env"], fixtures=[err("POST", "/environment/env-1/clone", 402,
     {"type": "https://qovery.com/problems/payment-required", "title": "Payment Required", "status": 402, "detail": "Your plan allows 2 environments."})],
     expect={"exit": 1, "stdout_contains": "402 Payment Required Payment Required (Your plan allows 2 environments.)"})
case("clone payment required without problem", [E, "clone", "-n", "new-env"],
     fixtures=[err("POST", "/environment/env-1/clone", 402, {"message": "plan limit"})],
     expect={"exit": 1, "stdout_contains": "no value given for required property title"})
case("clone payment required with a non-string title", [E, "clone", "-n", "new-env"],
     fixtures=[err("POST", "/environment/env-1/clone", 402, {"title": 402, "detail": "Your plan allows 2 environments."})],
     expect={"exit": 1, "stdout_contains": "cannot unmarshal number into Go struct field _PaymentRequiredProblemResponse.title of type string"})
case("clone missing --new-environment-name", [E, "clone"])
case("clone unknown environment", [E, "clone", "-n", "x", "-e", "nope"])
case("clone help", [E, "clone", "--help"])

# delete / redeploy / stop
case("delete", [E, "delete"])
case("delete --environment", [E, "delete", "--environment", "my-env", "--project", "my-project", "--organization", "my-org"])
case("delete api error", [E, "delete"], fixtures=[err("DELETE", "/environment/env-1", 403)])
case("delete --watch", [E, "delete", "-w"], fixtures=[statuses_fx("DELETING", "DELETED")], timeout=40)
case("delete unknown environment", [E, "delete", "--environment", "nope"])
case("redeploy", [E, "redeploy"])
case("redeploy api error", [E, "redeploy"], fixtures=[err("POST", "/environment/env-1/deploy")])
case("redeploy --watch error", [E, "redeploy", "--watch"], fixtures=[statuses_fx("DEPLOYING", "DEPLOYMENT_ERROR")], timeout=40)
case("stop", [E, "stop"])
case("stop api error", [E, "stop"], fixtures=[err("POST", "/environment/env-1/stop", 400)])
case("stop --watch", [E, "stop", "-w"], fixtures=[statuses_fx("STOPPED")])
case("stop no token", [E, "stop"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})

# statuses: a response the Go client cannot decode fails (the error text differs: serde vs Go, not compared)
for js in ([], ["--json"]):
    case("statuses type mismatch %s" % js, [E, "statuses"] + js, ignore=["stdout"],
         fixtures=[{"method": "GET", "path": "/environment/env-1/statuses",
                    "body": dict(statuses("DEPLOYED"), applications="x")}])
# deploy
case("deploy", [E, "deploy"])
case("deploy api error", [E, "deploy"], fixtures=[err("POST", "/environment/env-1/deploy", 409)])
case("deploy --watch", [E, "deploy", "-w"], fixtures=[statuses_fx("DEPLOYING", "DEPLOYED")], timeout=40)
case("deploy --skip-paused-services", [E, "deploy", "--skip-paused-services"])
case("deploy --skip-paused-services all stopped", [E, "deploy", "--skip-paused-services"], fixtures=[statuses_fx("STOPPED")])
case("deploy --skip-paused-services statuses error", [E, "deploy", "--skip-paused-services"], fixtures=[err("GET", "/environment/env-1/statuses")])
case("deploy --skip-paused-services with --applications", [E, "deploy", "--skip-paused-services", "--applications", "my-app"])
case("deploy --services", [E, "deploy", "--services",
     '{"applications":[{"application_id":"app-1","git_commit_id":null}],"databases":["db-1"],"jobs":null,"extra":{"a":1}}'])
case("deploy --services invalid json", [E, "deploy", "--services", "{nope"])
# --services is decoded like the Go client models (type errors, required properties, null handling, key case)
for i, services in enumerate([
        '[]', '{"applications":"x"}', '{"DATABASES":"x"}', '{"databases":["a",1]}', '{"applications":[1]}',
        '{"applications":[null]}', '{"containers":[{"image_tag":"t"}]}', '{"applications":[{"git_commit_id":5,"application_id":2}]}',
        '{"jobs":[1]}', '{"terraforms":[{"id":3}]}', '{"databases":"x","applications":[{}]}', '{"applications":[{}],"databases":"x"}',
        '{"applications":[{"application_id":null}],"databases":[null,"d"],"jobs":[null,{"id":null}],"helms":null}',
        '{"terraforms":[{"id":null,"action":null,"git_commit_id":null}],"Databases":["a"],"x":null}',
        '{"jobs":[{"ID":"j","image_tag":null}],"applications":[{"application_id":"a","GIT_COMMIT_ID":"b"}]}']):
    case("deploy --services decoding %d" % i, [E, "deploy", "--services", services])
case("deploy --services api error", [E, "deploy", "--services", '{"databases":["db-1"]}'],
     fixtures=[err("POST", "/environment/env-1/service/deploy", 400)])
case("deploy --applications", [E, "deploy", "--applications", "my-app"])
case("deploy --applications commit", [E, "deploy", "--applications", "my-app:abc,my-app:latest"])
case("deploy --applications unknown", [E, "deploy", "--applications", "nope"])
case("deploy --applications commit api error", [E, "deploy", "--applications", "my-app:latest"],
     fixtures=[err("GET", "/application/app-1/commit")])
case("deploy --containers", [E, "deploy", "--containers", "my-container:v2,my-container"])
case("deploy --containers unknown", [E, "deploy", "--containers", "nope:v1"])
case("deploy --containers git container", [E, "deploy", "--containers", "git-container,my-container:v2"],
     fixtures=[GIT_CONTAINERS])
case("deploy --containers git container tag", [E, "deploy", "--containers", "my-container:v2,git-container:v3"],
     fixtures=[GIT_CONTAINERS])
case("deploy --cronjobs", [E, "deploy", "--cronjobs", "my-cron:latest"])
case("deploy --cronjobs commit", [E, "deploy", "--cronjobs", "my-cron:abc"])
case("deploy --lifecycles", [E, "deploy", "--lifecycles", "my-lifecycle:1.2"])
case("deploy --lifecycles and --cronjobs", [E, "deploy", "--lifecycles", "my-lifecycle", "--cronjobs", "my-cron"])
case("deploy --lifecycles unknown", [E, "deploy", "--lifecycles", "nope"])
case("deploy --cronjobs unknown", [E, "deploy", "--cronjobs", "nope"])
case("deploy --lifecycles with a cron job (Go nil pointer panic)", [E, "deploy", "--lifecycles", "my-cron"], ignore=["stderr"])
case("deploy --helms", [E, "deploy", "--helms", "my-helm:19.0.0"])
case("deploy --helms git latest", [E, "deploy", "--helms", "my-helm:latest"], fixtures=[{"method": "GET", "path": "/environment/env-1/helm",
     "body": {"results": [{"id": "helm-1", "created_at": "2024-05-01T10:00:00Z", "environment": {"id": "env-1"}, "name": "my-helm",
              "auto_preview": False, "auto_deploy": False, "arguments": [], "allow_cluster_wide_resources": False,
              "values_override": {"set": [], "set_string": [], "set_json": [], "file": None}, "icon_uri": "x", "service_type": "HELM",
              "source": {"git": {"git_repository": {"provider": "GITHUB", "owner": "me", "url": "https://github.com/me/h.git",
                                                    "name": "me/h", "branch": "main", "root_path": "/", "has_access": True}}}}]}}])
case("deploy --helms unknown", [E, "deploy", "--helms", "nope"])
case("deploy --helms api error", [E, "deploy", "--helms", "my-helm"], fixtures=[err("GET", "/environment/env-1/helm")])
case("deploy services api error", [E, "deploy", "--containers", "my-container"], fixtures=[err("POST", "/environment/env-1/service/deploy")])
case("deploy unknown environment", [E, "deploy", "--environment", "nope"])

# update
case("update", [E, "update", "-e", "my-env"])
case("update --name --type", [E, "update", "--environment", "my-env", "--name", "renamed", "--type", "production"])
case("update --type unknown", [E, "update", "--environment", "my-env", "--type", "preview"])
case("update unknown environment", [E, "update", "--environment", "nope"])
case("update no --environment", [E, "update"])
case("update api error", [E, "update", "-e", "my-env"], fixtures=[err("PUT", "/environment/env-1", 400)])
case("update list api error", [E, "update", "-e", "my-env"], fixtures=[err("GET", "/project/proj-1/environment")])
case("update unknown project", [E, "update", "-e", "my-env", "-p", "nope"])
case("update api error with detail", [E, "update", "-e", "my-env", "--name", "taken"],
     fixtures=[err("PUT", "/environment/env-1", 400, {"status": 400, "detail": "an environment with this name already exists"})],
     expect={"exit": 1, "stdout_contains": "400 Bad Request: an environment with this name already exists",
             "requests": ["GET /project/proj-1/environment", "PUT /environment/env-1"]})
case("update extra args", [E, "update", "-e", "my-env", "foo"],
     expect={"exit": 0, "stdout_contains": "unknown command \"foo\" for \"qovery environment update\"", "requests": []})
case("update help", [E, "update", "--help"])

# update --isolated (the status GET runs after the PUT, only with the flag)
PREVIEW_ENVIRONMENTS = [{"method": "GET", "path": "/project/proj-1/environment", "status": 200,
                         "body": {"results": [dict(ENVIRONMENT, mode="PREVIEW")]}}]
STATUS_PENDING_ON = [{"method": "GET", "path": "/environment/env-1/networkIsolationStatus", "status": 200,
                      "body": {"isolated": True, "state": "PENDING_REDEPLOY", "reason": "SETTINGS_CHANGED"}}]
STATUS_PENDING_OFF = [{"method": "GET", "path": "/environment/env-1/networkIsolationStatus", "status": 200,
                       "body": {"isolated": False, "state": "PENDING_REDEPLOY", "reason": "SETTINGS_CHANGED"}}]
case("update --isolated=true", [E, "update", "-e", "my-env", "--isolated=true"], fixtures=STATUS_PENDING_ON)
case("update --isolated", [E, "update", "-e", "my-env", "--isolated"], fixtures=STATUS_PENDING_ON)
case("update --isolated=false", [E, "update", "-e", "my-env", "--isolated=false"], fixtures=STATUS_PENDING_OFF)
# The root command exits 0 on every flag or argument error, as on main: what matters is that nothing is sent
case("update --isolated false (positional)", [E, "update", "-e", "my-env", "--isolated", "false"], fixtures=STATUS_PENDING_ON,
     expect={"exit": 0, "stdout_contains": "unknown command \"false\" for \"qovery environment update\"", "requests": []})
case("update --isolated=nope", [E, "update", "-e", "my-env", "--isolated=nope"])
case("update --name --type --isolated", [E, "update", "-e", "my-env", "--name", "renamed", "--type", "staging", "--isolated=true"],
     fixtures=STATUS_PENDING_ON)
case("update preview", [E, "update", "-e", "my-env"], fixtures=PREVIEW_ENVIRONMENTS)
case("update preview --name", [E, "update", "-e", "my-env", "--name", "renamed"], fixtures=PREVIEW_ENVIRONMENTS)
case("update preview --isolated=true", [E, "update", "-e", "my-env", "--isolated=true"], fixtures=PREVIEW_ENVIRONMENTS + STATUS_PENDING_ON)
case("update --isolated=true refused", [E, "update", "-e", "my-env", "--isolated=true"],
     fixtures=[err("PUT", "/environment/env-1", 400, {"status": 400,
               "detail": "the cluster's engine doesn't apply network isolation yet: update the engine first"})],
     expect={"exit": 1,
             "stdout_contains": "400 Bad Request: the cluster's engine doesn't apply network isolation yet: update the engine first",
             "requests": ["GET /project/proj-1/environment", "PUT /environment/env-1"]})
case("update --isolated=true status api error", [E, "update", "-e", "my-env", "--isolated=true"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus", 404, {"status": 404, "detail": "environment not found"})])
case("update --isolated=false status api error 500", [E, "update", "-e", "my-env", "--isolated=false"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus")])
case("update --name --isolated status api error", [E, "update", "-e", "my-env", "--name", "renamed", "--isolated=true"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus", 403, {"status": 403, "detail": "you can't read this environment"})])
case("update -o -p --isolated status api error", [E, "update", "-o", "my-org", "-p", "my-project", "-e", "my-env", "--isolated=true"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus")])
case("update --organization --isolated status api error", [E, "update", "--organization", "my-org", "-e", "my-env", "--isolated=false"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus")])
case("update --name with a space --isolated status api error", [E, "update", "-e", "my-env", "--name", "my env", "--isolated=true"],
     fixtures=[err("GET", "/environment/env-1/networkIsolationStatus")])
case("update --isolated=true unknown reason", [E, "update", "-e", "my-env", "--isolated=true"],
     fixtures=[{"method": "GET", "path": "/environment/env-1/networkIsolationStatus", "status": 200,
                "body": {"isolated": True, "state": "NOT_APPLIED", "reason": "NEW_REASON"}}])

# isolation
ISOLATION_PATH = "/environment/env-1/networkIsolationStatus"
ISOLATION_REASONS = ["BASE_POLICY_ONLY", "ISOLATION_OFF", "KILL_SWITCH_ON", "CLUSTER_NOT_SUPPORTED", "ARGOCD_DISCOVERED",
                     "NEVER_DEPLOYED", "SETTINGS_CHANGED", "LAST_DEPLOYMENT_FAILED", "ENGINE_OUTDATED", "ENGINE_VERSION_UNKNOWN"]

def isolation_fx(isolated, state, reason):
    return [{"method": "GET", "path": ISOLATION_PATH, "status": 200,
             "body": {"isolated": isolated, "state": state, "reason": reason}}]

def isolation_cases(label, isolated, state, reason):
    case("isolation " + label, [E, "isolation", "-e", "my-env"], fixtures=isolation_fx(isolated, state, reason))
    case("isolation --json " + label, [E, "isolation", "-e", "my-env", "--json"], fixtures=isolation_fx(isolated, state, reason))

isolation_cases("applied", True, "APPLIED", None)
for reason in ISOLATION_REASONS:
    isolation_cases(reason, reason != "ISOLATION_OFF", "NOT_APPLIED", reason)
isolation_cases("pending redeploy", True, "PENDING_REDEPLOY", "SETTINGS_CHANGED")
isolation_cases("unknown state value", True, "UNKNOWN", "ENGINE_VERSION_UNKNOWN")
isolation_cases("unknown reason", True, "NOT_APPLIED", "NEW_REASON")
isolation_cases("unknown state", False, "QUARANTINED", None)
isolation_cases("null reason pending", True, "PENDING_REDEPLOY", None)
case("isolation --organization --project", [E, "isolation", "-o", "my-org", "-p", "my-project", "--environment", "my-env"],
     fixtures=isolation_fx(True, "APPLIED", None))
ERRORS_ON_STDERR = {"exit": 1, "stdout": ""}
case("isolation unknown environment", [E, "isolation", "-e", "nope"], expect=ERRORS_ON_STDERR)
case("isolation --json unknown environment", [E, "isolation", "-e", "nope", "--json"], expect=ERRORS_ON_STDERR)
case("isolation no --environment", [E, "isolation"])
case("isolation unknown project", [E, "isolation", "-e", "my-env", "-p", "nope"])
case("isolation list api error", [E, "isolation", "-e", "my-env"], fixtures=[err("GET", "/project/proj-1/environment")], expect=ERRORS_ON_STDERR)
case("isolation api error 403", [E, "isolation", "-e", "my-env"],
     fixtures=[err("GET", ISOLATION_PATH, 403, {"status": 403, "detail": "you can't read this environment"})],
     expect=ERRORS_ON_STDERR)
case("isolation api error 404", [E, "isolation", "-e", "my-env"],
     fixtures=[err("GET", ISOLATION_PATH, 404, {"status": 404, "detail": "environment not found"})],
     expect=ERRORS_ON_STDERR)
case("isolation --json api error", [E, "isolation", "-e", "my-env", "--json"],
     fixtures=[err("GET", ISOLATION_PATH, 404, {"status": 404, "detail": "environment not found"})],
     expect=ERRORS_ON_STDERR)
for label, body in [("array", [True, "APPLIED", None]), ("empty object", {}),
                    ("no isolated", {"state": "APPLIED", "reason": None}), ("no state", {"isolated": True, "reason": None})]:
    case("isolation malformed status " + label, [E, "isolation", "-e", "my-env"],
         fixtures=[{"method": "GET", "path": ISOLATION_PATH, "status": 200, "body": body}], expect=ERRORS_ON_STDERR)
case("isolation extra args", [E, "isolation", "-e", "my-env", "false"], fixtures=isolation_fx(True, "APPLIED", None))
case("isolation unknown flag", [E, "isolation", "--nope"])
case("isolation help", [E, "isolation", "--help"])

ISOLATED_ENVIRONMENTS = [{"method": "GET", "path": "/project/proj-1/environment", "status": 200,
                          "body": {"results": [dict(ENVIRONMENT, isolated=True, isolation_open_ports=[
                              {"service_id": "app-1", "port": 8080, "protocol": "TCP"},
                              {"service_id": "app-1", "port": 53, "protocol": "UDP"}])]}}]
case("list isolated environment", [E, "list"], fixtures=ISOLATED_ENVIRONMENTS)
case("list --json isolated environment", [E, "list", "--json"], fixtures=ISOLATED_ENVIRONMENTS)

# deployment list
case("deployment list", [E, "deployment", "list"])
case("deployment list --json", [E, "deployment", "list", "--json"])
case("deployment list empty", [E, "deployment", "list"], fixtures=[{"method": "GET", "path": "/environment/env-1/deploymentHistory", "body": {"page": 1, "page_size": 10, "results": []}}])
case("deployment list --json empty", [E, "deployment", "list", "--json"], fixtures=[{"method": "GET", "path": "/environment/env-1/deploymentHistory", "body": {"page": 1, "page_size": 10, "results": []}}])
case("deployment list api error", [E, "deployment", "list"], fixtures=[err("GET", "/environment/env-1/deploymentHistory")])
case("deployment list unknown environment", [E, "deployment", "list", "--environment", "nope"])

# deployment logs
D = [E, "deployment", "logs"]
case("logs", D)
case("logs --json", D + ["--json"])
case("logs --execution-id", D + ["--execution-id", "exec-9"], fixtures=[logs_fx(LOGS_OK[:3], "exec-9")])
case("logs --id (KNOWN DRIFT: pflag normalize alias of --execution-id, unsupported by qovery_cobra)", D + ["--id", "exec-9"],
     fixtures=[logs_fx(LOGS_OK[:3], "exec-9")])
case("logs --service", D + ["--service", "my-app"])
case("logs -s terraform --json", D + ["-s", "S3", "--json"])
case("logs --service-id", D + ["--service-id", "tf-1"])
case("logs --service unknown", D + ["--service", "nope"])
case("logs --service unknown env only", D + ["--service", "nope"], fixtures=[logs_fx(LOGS_ENV_ONLY)])
case("logs --pre-check", D + ["--pre-check"])
case("logs --errors-only", D + ["--errors-only"])
case("logs --errors-only --json", D + ["--errors-only", "--json"])
case("logs --errors-only --service", D + ["--errors-only", "--service", "my-app"])
case("logs --errors-only no errors", D + ["--errors-only"], fixtures=[logs_fx(LOGS_OK)])
case("logs --errors-only --service no errors", D + ["--errors-only", "-s", "S3"])
case("logs --errors-only --service unknown", D + ["--errors-only", "-s", "nope"])
case("logs --pre-check --errors-only", D + ["--pre-check", "--errors-only"])
case("logs --pre-check with --service", D + ["--pre-check", "--service", "my-app"])
case("logs --service and --service-id", D + ["--service", "my-app", "--service-id", "app-1"])
case("logs empty", D, fixtures=[logs_fx([])])
case("logs empty --json", D + ["--json"], fixtures=[logs_fx([])])
case("logs null --json", D + ["--json"], fixtures=[logs_fx(None)])
case("logs api error", D, fixtures=[err("GET", "/environment/env-1/logs")])
case("logs unknown environment", D + ["--environment", "nope"])
case("logs no token", D, env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})

# deployment explain
X = [E, "deployment", "explain"]
case("explain", X)
case("explain --id", X + ["--id", "exec-9"], fixtures=[logs_fx(LOGS_OK[:5], "exec-9")])
for lvl in ["all", "stage", "service", "step", "message", ""]:
    case("explain --level " + (lvl or "(empty)"), X + ["--level", lvl])
case("explain invalid level", X + ["--level", "nope"])
case("explain empty logs", X, fixtures=[logs_fx([])])
case("explain env api error", X, fixtures=[err("GET", "/environment/env-1", 404)])
case("explain logs api error", X, fixtures=[err("GET", "/environment/env-1/logs")])
case("explain unknown environment", X + ["--environment", "nope"])

# isolation source list|add|remove
SRC_PATH = "/environment/env-1/allowedTrafficSources"
CAND_PATH = "/environment/env-1/allowedTrafficSourceCandidates"
SRC = [E, "isolation", "source"]
UUID_PROD = "11111111-1111-1111-1111-111111111111"
UUID_PROD_B = "22222222-2222-2222-2222-222222222222"
UUID_STAGING = "33333333-3333-3333-3333-333333333333"
UUID_HIDDEN = "44444444-4444-4444-4444-444444444444"
UUID_SLASH = "55555555-5555-5555-5555-555555555555"
UUID_PROJ_A = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
UUID_PROJ_B = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
UUID_NEW = "99999999-9999-9999-9999-999999999999"

def src_env(id_, name, project, state="APPLIED", reason=None, count=None):
    return {"kind": "ENVIRONMENT", "id": id_, "name": name, "visible": True, "project_id": "p-" + project,
            "project_name": project, "cluster_id": "cluster-1", "cluster_name": "my-cluster",
            "environment_count_on_cluster": count, "state": state, "reason": reason}

def src_project(id_, name, state="APPLIED", reason=None, count=2):
    return {"kind": "PROJECT", "id": id_, "name": name, "visible": True, "project_id": None, "project_name": None,
            "cluster_id": None, "cluster_name": None, "environment_count_on_cluster": count, "state": state, "reason": reason}

def src_hidden(kind, id_):
    return {"kind": kind, "id": id_, "name": None, "visible": False, "project_id": None, "project_name": None,
            "cluster_id": None, "cluster_name": None, "environment_count_on_cluster": None, "state": "NOT_APPLIED",
            "reason": "NOT_ON_CLUSTER"}

def sources_body(sources, removed=None, isolated=True, state="PENDING_REDEPLOY", reason="SETTINGS_CHANGED"):
    return {"cluster_id": "cluster-1", "cluster_name": "my-cluster",
            "isolation": {"isolated": isolated, "state": state, "reason": reason},
            "sources": sources, "removed_since_last_deploy": removed or []}

def sources_get(body, status=200):
    return {"method": "GET", "path": SRC_PATH, "status": status, "body": body}

def sources_put(body, status=200):
    return {"method": "PUT", "path": SRC_PATH, "status": status, "body": body}

CANDIDATES = {
    "environments": [
        {"id": UUID_PROD, "name": "production", "project_id": "p-acme", "project_name": "acme"},
        {"id": UUID_PROD_B, "name": "production", "project_id": "p-beta", "project_name": "beta"},
        {"id": UUID_STAGING, "name": "staging", "project_id": "p-acme", "project_name": "acme"},
        {"id": UUID_SLASH, "name": "blue/green", "project_id": "p-acme", "project_name": "acme"},
    ],
    "projects": [{"id": UUID_PROJ_A, "name": "acme", "environment_count_on_cluster": 3},
                 {"id": UUID_PROJ_B, "name": "beta", "environment_count_on_cluster": 1}],
}
cand_fx = {"method": "GET", "path": CAND_PATH, "status": 200, "body": CANDIDATES}

MIXED = [src_env(UUID_PROD, "production", "acme"), src_project(UUID_PROJ_A, "acme"), src_hidden("ENVIRONMENT", UUID_HIDDEN),
         src_env(UUID_STAGING, "staging", "acme", "PENDING_REDEPLOY", "CHANGED_SINCE_LAST_DEPLOY")]
ONE_ENV = [src_env(UUID_PROD, "production", "acme")]
SRC_ERR = {"exit": 1, "stdout": ""}

case("isolation source (group)", SRC)
case("isolation source list --help", SRC + ["list", "--help"])
case("isolation source add --help", SRC + ["add", "--help"])
case("isolation source remove --help", SRC + ["remove", "--help"])
case("isolation --help (source listed)", [E, "isolation", "--help"])
case("isolation unknown sub", [E, "isolation", "nope"])
case("isolation source unknown sub", SRC + ["nope"], expect={"requests": [], "stdout_contains": "unknown command \"nope\" for \"qovery environment isolation source\""})

# list
L = SRC + ["list", "-e", "my-env"]
case("isolation source list", L, fixtures=[sources_get(sources_body(MIXED))],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source list --json", L + ["--json"], fixtures=[sources_get(sources_body(MIXED))])
case("isolation source list empty", L, fixtures=[sources_get(sources_body([], isolated=False, state="NOT_APPLIED", reason="ISOLATION_OFF"))],
     expect={"exit": 0, "stdout_contains": "No allowed traffic sources."})
case("isolation source list --json empty", L + ["--json"], fixtures=[sources_get(sources_body([]))])
case("isolation source list removed section", L,
     fixtures=[sources_get(sources_body(ONE_ENV, removed=[{"kind": "PROJECT", "id": UUID_PROJ_B, "name": "beta", "visible": True},
                                                          {"kind": "ENVIRONMENT", "id": UUID_HIDDEN, "name": None, "visible": False}]))],
     expect={"exit": 0, "stdout_contains": "Removed since the last deploy (may still connect until the next successful deploy or restart)"})
case("isolation source list --json removed", L + ["--json"],
     fixtures=[sources_get(sources_body(ONE_ENV, removed=[{"kind": "PROJECT", "id": UUID_PROJ_B, "name": "beta", "visible": True}]))])
UNKNOWN_SOURCES = [dict(src_env(UUID_PROD, "production", "acme"), state="QUARANTINED", reason="NEW_REASON", environment_count_on_cluster=4),
                   dict(src_hidden("ENVIRONMENT", UUID_HIDDEN), kind="TEAM", state="NEW_STATE", reason=None),
                   src_env(UUID_STAGING, "a <b> & c", "acme", "UNKNOWN", "ENVIRONMENT_STATUS")]
case("isolation source list unknown enum values", L, fixtures=[sources_get(sources_body(UNKNOWN_SOURCES, state="QUARANTINED", reason="NEW_REASON"))],
     expect={"exit": 0, "stdout_contains": "this CLI version doesn't know this kind: run qovery upgrade"})
case("isolation source list --json unknown enum values", L + ["--json"],
     fixtures=[sources_get(sources_body(UNKNOWN_SOURCES, state="QUARANTINED", reason="NEW_REASON"))])
case("isolation source list null cluster", L + ["--json"],
     fixtures=[sources_get(dict(sources_body(ONE_ENV), cluster_id=None, cluster_name=None))])
case("isolation source list no removed key", L + ["--json"],
     fixtures=[sources_get({"isolation": {"isolated": True, "state": "APPLIED"}, "sources": []})])
case("isolation source list --organization --project", SRC + ["list", "-o", "my-org", "-p", "my-project", "--environment", "my-env"],
     fixtures=[sources_get(sources_body(ONE_ENV))])
case("isolation source list unknown environment", SRC + ["list", "-e", "nope"], expect=SRC_ERR)
case("isolation source list no --environment", SRC + ["list"])
case("isolation source list unknown project", L + ["-p", "nope"])
case("isolation source list extra args", L + ["x"], fixtures=[sources_get(sources_body(ONE_ENV))])
IP_BLOCKED = {"error": "IP_NOT_ALLOWED", "message": "this address is not allowed", "client_ip": "203.0.113.7", "request_id": "r1"}
for verb, extra in [("list", []), ("add", ["--source-project", UUID_PROJ_B]), ("remove", ["--source-project", UUID_PROJ_B])]:
    base = SRC + [verb, "-e", "my-env"] + extra
    case("isolation source %s A3 environment lookup 403 IP_NOT_ALLOWED" % verb, base,
         fixtures=[err("GET", "/project/proj-1/environment", 403, IP_BLOCKED)],
         expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment"]})
    case("isolation source %s A3 environment lookup 403 without IP code" % verb, base,
         fixtures=[err("GET", "/project/proj-1/environment", 403, {"error": "BRAND_NEW", "message": "no"})],
         expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment"]})
    case("isolation source %s A3 organization lookup 403 IP_NOT_ALLOWED" % verb, SRC + [verb, "-o", "my-org", "-e", "my-env"] + extra,
         fixtures=[err("GET", "/organization", 403, IP_BLOCKED)],
         expect={"exit": 1, "stdout": "", "requests": ["GET /organization"]})
    case("isolation source %s A3 project lookup 403 IP_NOT_ALLOWED" % verb, SRC + [verb, "-p", "my-project", "-e", "my-env"] + extra,
         fixtures=[err("GET", "/organization/org-1/project", 403, IP_BLOCKED)],
         expect={"exit": 1, "stdout": "", "requests": ["GET /organization/org-1/project"]})
case("isolation source list list api error", L, fixtures=[err("GET", "/project/proj-1/environment")], expect=SRC_ERR)
for label, body in [("no sources", {"isolation": {"isolated": True, "state": "APPLIED"}}),
                    ("null sources", {"isolation": {"isolated": True, "state": "APPLIED"}, "sources": None}),
                    ("no isolation", {"sources": []}), ("array", []),
                    ("entry without id", {"isolation": {"isolated": True, "state": "APPLIED"}, "sources": [{"kind": "PROJECT"}]})]:
    case("isolation source list malformed " + label, L, fixtures=[sources_get(body)],
         expect={"exit": 1, "stdout": ""})
case("isolation source list api error 404", L, fixtures=[sources_get({"status": 404, "detail": "environment not found"}, 404)], expect=SRC_ERR)
case("isolation source list api error 500", L, fixtures=[sources_get({"message": "boom"}, 500)], expect=SRC_ERR)
case("isolation source list 403 IP_NOT_ALLOWED", L,
     fixtures=[sources_get({"error": "IP_NOT_ALLOWED", "message": "this address is not allowed", "client_ip": "203.0.113.7", "request_id": "r1"}, 403)],
     expect=SRC_ERR)
case("isolation source list 403 other code", L,
     fixtures=[sources_get({"error": "BRAND_NEW", "message": "no", "client_ip": None, "request_id": "r1"}, 403)], expect=SRC_ERR)

# add
A = SRC + ["add", "-e", "my-env"]
NEW_ENV_PROJ = MIXED + [src_env(UUID_PROD_B, "production", "beta"), src_project(UUID_PROJ_B, "beta")]
PUT_OK = sources_put(sources_body(NEW_ENV_PROJ))
GET_MIXED = sources_get(sources_body(MIXED))
CALLS_ADD_NAME = ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH, "PUT " + SRC_PATH]
case("isolation source add environment by name and project by name", A + ["--source-environment", "beta/production", "--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME, "stdout_contains": "Allowed traffic sources updated: added production, beta"})
case("isolation source add by id", A + ["--source-environment", UUID_NEW, "--source-project", UUID_PROJ_B],
     fixtures=[GET_MIXED, PUT_OK], expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH, "PUT " + SRC_PATH]})
case("isolation source add --json", A + ["--source-project", "beta", "--json"], fixtures=[cand_fx, GET_MIXED, PUT_OK])
case("isolation source add isolation off", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(sources_body(NEW_ENV_PROJ, isolated=False, state="NOT_APPLIED", reason="ISOLATION_OFF"))],
     expect={"exit": 0, "stdout_contains": "Allowed traffic sources updated: added beta"})
case("isolation source add isolation off -o -p", SRC + ["add", "-o", "my org", "-p", "my-project", "-e", "my-env", "--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(sources_body(NEW_ENV_PROJ, isolated=False, state="NOT_APPLIED", reason="ISOLATION_OFF"))])
case("isolation source add isolation off --json", A + ["--source-project", "beta", "--json"],
     fixtures=[cand_fx, GET_MIXED, sources_put(sources_body(NEW_ENV_PROJ, isolated=False, state="NOT_APPLIED", reason="ISOLATION_OFF"))])
case("isolation source add repeated flags", A + ["--source-environment", "staging", "--source-environment", UUID_NEW, "--source-project", "beta", "--source-project", UUID_PROJ_B],
     fixtures=[cand_fx, sources_get(sources_body(ONE_ENV)), PUT_OK])
case("isolation source add value with a comma", A + ["--source-environment", "a,b"], fixtures=[cand_fx, GET_MIXED],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add A1 name in two projects", A + ["--source-environment", "production"], fixtures=[cand_fx, GET_MIXED],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add A1 unique plain name", A + ["--source-environment", "staging"],
     fixtures=[cand_fx, sources_get(sources_body(ONE_ENV)), PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add A1 project/environment", A + ["--source-environment", "acme/staging"],
     fixtures=[cand_fx, sources_get(sources_body(ONE_ENV)), PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add A1 name holding a slash", A + ["--source-environment", "blue/green", "--source-environment", "acme/blue/green"],
     fixtures=[cand_fx, sources_get(sources_body(ONE_ENV)), PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add A1 not found", A + ["--source-environment", "nope", "--source-environment", "acme/nope", "--source-project", "nope"],
     fixtures=[cand_fx, GET_MIXED],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
AMBIG_CAND = {"environments": [
    {"id": UUID_PROD, "name": "beta/production", "project_id": "p-acme", "project_name": "acme"},
    {"id": UUID_PROD_B, "name": "production", "project_id": "p-beta", "project_name": "beta"},
    {"id": UUID_STAGING, "name": "a/b", "project_id": "p-acme", "project_name": "acme"},
    {"id": UUID_SLASH, "name": "a/b", "project_id": "p-beta", "project_name": "beta"}], "projects": []}
ambig_fx = {"method": "GET", "path": CAND_PATH, "status": 200, "body": AMBIG_CAND}
case("isolation source add A1 literal name and project/environment both match", A + ["--source-environment", "beta/production"],
     fixtures=[ambig_fx, GET_MIXED, PUT_OK], expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add A1 literal name resolved by its project", A + ["--source-environment", "acme/beta/production"],
     fixtures=[ambig_fx, sources_get(sources_body([])), PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add A1 literal name in two projects", A + ["--source-environment", "a/b"],
     fixtures=[ambig_fx, GET_MIXED, PUT_OK], expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add one bad value writes nothing", A + ["--source-environment", "staging", "--source-environment", "nope"],
     fixtures=[cand_fx, sources_get(sources_body(ONE_ENV)), PUT_OK],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add already on the list", A + ["--source-environment", "acme/production", "--source-project", UUID_PROJ_A],
     fixtures=[cand_fx, GET_MIXED, PUT_OK],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source add already on the list --json", A + ["--source-environment", "acme/production", "--json"],
     fixtures=[cand_fx, GET_MIXED, PUT_OK])
case("isolation source add hidden entry already on the list", A + ["--source-environment", UUID_HIDDEN],
     fixtures=[GET_MIXED, PUT_OK], expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source add mixed new and already on the list", A + ["--source-environment", "acme/production", "--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add same value twice", A + ["--source-project", "beta", "--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, PUT_OK], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source add no value", A, expect={"exit": 1, "stdout": "", "requests": []})
case("isolation source add unknown environment", SRC + ["add", "-e", "nope", "--source-project", "beta"], expect=SRC_ERR)
case("isolation source add no --environment", SRC + ["add", "--source-project", "beta"])
case("isolation source add extra args", A + ["x", "--source-project", "beta"], fixtures=[cand_fx, GET_MIXED, PUT_OK])
PROBLEM = {"type": "about:blank", "title": "Bad Request", "status": 400, "instance": SRC_PATH}
case("isolation source add 400 indexed errors", A + ["--source-environment", "acme/staging", "--source-project", UUID_PROJ_B],
     fixtures=[cand_fx, sources_get(sources_body(MIXED[:3])), sources_put(dict(PROBLEM, detail="DIFFERENT_CLUSTER; SOURCE_NOT_FOUND", errors=[
         {"code": "DIFFERENT_CLUSTER", "index": 3, "kind": "ENVIRONMENT", "id": UUID_STAGING, "message": "the environment is on another cluster"},
         {"code": "SOURCE_NOT_FOUND", "index": 4, "kind": "PROJECT", "id": UUID_PROJ_B, "message": "no such project"},
         {"code": "SOURCE_NOT_FOUND", "index": 2, "kind": "ENVIRONMENT", "id": UUID_HIDDEN, "message": "gone"},
         {"code": "SELF_REFERENCE", "index": 0, "kind": "ENVIRONMENT", "id": UUID_PROD, "message": "an environment can't allow itself"}]), 400)],
     expect={"exit": 1, "stdout": ""})
case("isolation source add 400 NOT_AVAILABLE_YET", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(dict(PROBLEM, detail="NOT_AVAILABLE_YET", errors=[
         {"code": "NOT_AVAILABLE_YET", "index": None, "kind": None, "id": None, "message": "the cluster's engine doesn't apply allowed traffic sources yet"}]), 400)],
     expect={"exit": 1, "stdout": "", "requests": CALLS_ADD_NAME})
case("isolation source add 400 TOO_MANY_SOURCES and unknown code", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(dict(PROBLEM, detail="x", errors=[
         {"code": "TOO_MANY_SOURCES", "index": None, "message": "at most 50 sources"},
         {"code": "BRAND_NEW_CODE", "index": 99, "message": "new"}]), 400)], expect=SRC_ERR)
case("isolation source add 400 without errors", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(dict(PROBLEM, detail="the body can't be read"), 400)], expect=SRC_ERR)
case("isolation source add 400 empty errors", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(dict(PROBLEM, detail="nothing to say", errors=[]), 400)], expect=SRC_ERR)
case("isolation source add 400 malformed errors", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put(dict(PROBLEM, detail="odd", errors=["x"]), 400)], expect=SRC_ERR)
case("isolation source add 403 MANAGER hint", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, {"method": "PUT", "path": SRC_PATH, "status": 403, "body_raw": "", "headers": {"Content-Type": "application/json"}}],
     expect=SRC_ERR)
case("isolation source add 403 other error code", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put({"error": "BRAND_NEW", "message": "nope", "client_ip": None, "request_id": "r"}, 403)], expect=SRC_ERR)
case("isolation source add A3 403 IP_NOT_ALLOWED with client_ip", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put({"error": "IP_NOT_ALLOWED", "message": "this address is not allowed", "client_ip": "203.0.113.7", "request_id": "r"}, 403)],
     expect=SRC_ERR)
case("isolation source add A3 403 IP_NOT_ALLOWED without client_ip", A + ["--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, sources_put({"error": "IP_NOT_ALLOWED", "message": "this address is not allowed", "client_ip": None, "request_id": "r"}, 403)],
     expect=SRC_ERR)
case("isolation source add A3 candidates 403 IP_NOT_ALLOWED", A + ["--source-project", "beta"],
     fixtures=[{"method": "GET", "path": CAND_PATH, "status": 403, "body": {"error": "IP_NOT_ALLOWED", "message": "blocked", "client_ip": "198.51.100.2", "request_id": "r"}}],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH]})
case("isolation source add A3 list 403 IP_NOT_ALLOWED", A + ["--source-project", UUID_PROJ_B],
     fixtures=[sources_get({"error": "IP_NOT_ALLOWED", "message": "blocked", "client_ip": "198.51.100.2", "request_id": "r"}, 403)],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source add candidates api error", A + ["--source-project", "beta"], fixtures=[err("GET", CAND_PATH)], expect=SRC_ERR)
case("isolation source add candidates malformed", A + ["--source-project", "beta"],
     fixtures=[{"method": "GET", "path": CAND_PATH, "status": 200, "body": {"environments": "x"}}], expect=SRC_ERR)
case("isolation source add list api error", A + ["--source-project", "beta"], fixtures=[cand_fx, err("GET", SRC_PATH, 404, {"detail": "environment not found"})], expect=SRC_ERR)
case("isolation source add put api error 500", A + ["--source-project", "beta"], fixtures=[cand_fx, GET_MIXED, err("PUT", SRC_PATH)], expect=SRC_ERR)
case("isolation source add put malformed response", A + ["--source-project", "beta"], fixtures=[cand_fx, GET_MIXED, sources_put({"isolation": None})], expect=SRC_ERR)

# remove
R = SRC + ["remove", "-e", "my-env"]
LEFT = [MIXED[1], MIXED[2], MIXED[3]]
PUT_LEFT = sources_put(sources_body(LEFT))
case("isolation source remove hidden entry by id", R + ["--source-environment", UUID_HIDDEN],
     fixtures=[GET_MIXED, sources_put(sources_body([MIXED[0], MIXED[1], MIXED[3]]))],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH, "PUT " + SRC_PATH],
             "stdout_contains": "Allowed traffic sources updated: removed (hidden) " + UUID_HIDDEN})
case("isolation source remove by name", R + ["--source-environment", "staging", "--source-project", "acme"],
     fixtures=[cand_fx, GET_MIXED, sources_put(sources_body([MIXED[0], MIXED[2]]))],
     expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source remove --json", R + ["--source-project", UUID_PROJ_A, "--json"], fixtures=[GET_MIXED, PUT_LEFT])
case("isolation source remove isolation off", R + ["--source-project", UUID_PROJ_A],
     fixtures=[GET_MIXED, sources_put(sources_body(LEFT, isolated=False, state="NOT_APPLIED", reason="ISOLATION_OFF"))])
case("isolation source remove last entry", R + ["--source-environment", UUID_PROD],
     fixtures=[sources_get(sources_body(ONE_ENV)), sources_put(sources_body([]))], expect={"exit": 0})
case("isolation source remove A2 name ambiguous among candidates but once on the list", R + ["--source-environment", "production"],
     fixtures=[cand_fx, GET_MIXED, PUT_LEFT], expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source remove A2 name twice on the list", R + ["--source-environment", "production"],
     fixtures=[cand_fx, sources_get(sources_body([src_env(UUID_PROD, "production", "acme"), src_env(UUID_PROD_B, "production", "beta")])), PUT_LEFT],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source remove A2 project/environment picks one of two", R + ["--source-environment", "beta/production"],
     fixtures=[cand_fx, sources_get(sources_body([src_env(UUID_PROD, "production", "acme"), src_env(UUID_PROD_B, "production", "beta")])), PUT_LEFT],
     expect={"exit": 0, "requests": CALLS_ADD_NAME})
case("isolation source remove A2 name only among the candidates", R + ["--source-environment", "beta/production", "--source-project", "beta"],
     fixtures=[cand_fx, GET_MIXED, PUT_LEFT],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source remove A2 unknown name", R + ["--source-environment", "nope"], fixtures=[cand_fx, GET_MIXED, PUT_LEFT],
     expect={"exit": 1, "stdout": "", "requests": ["GET /project/proj-1/environment", "GET " + CAND_PATH, "GET " + SRC_PATH]})
case("isolation source remove A2 one unknown name among valid ones", R + ["--source-environment", "staging", "--source-project", "nope"],
     fixtures=[cand_fx, GET_MIXED, PUT_LEFT], expect={"exit": 1, "stdout": ""})
case("isolation source remove not on the list by id", R + ["--source-environment", UUID_NEW, "--source-project", UUID_PROJ_B],
     fixtures=[GET_MIXED, PUT_LEFT], expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source remove id of another kind", R + ["--source-project", UUID_PROD], fixtures=[GET_MIXED, PUT_LEFT],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source remove not on the list --json", R + ["--source-project", UUID_PROJ_B, "--json"], fixtures=[GET_MIXED, PUT_LEFT])
case("isolation source remove uppercase id", R + ["--source-project", UUID_PROJ_A.upper()], fixtures=[GET_MIXED, PUT_LEFT],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH, "PUT " + SRC_PATH],
             "stdout_contains": "Allowed traffic sources updated: removed acme"})
case("isolation source add uppercase id already on the list", A + ["--source-project", UUID_PROJ_A.upper()], fixtures=[GET_MIXED, PUT_OK],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH]})
case("isolation source add uppercase id", A + ["--source-project", UUID_PROJ_B.upper()], fixtures=[GET_MIXED, PUT_OK],
     expect={"exit": 0, "requests": ["GET /project/proj-1/environment", "GET " + SRC_PATH, "PUT " + SRC_PATH]})
case("isolation source remove no value", R, expect={"exit": 1, "stdout": "", "requests": []})
case("isolation source remove 400 names a kept entry", R + ["--source-project", UUID_PROJ_A],
     fixtures=[GET_MIXED, sources_put(dict(PROBLEM, detail="x", errors=[
         {"code": "SOURCE_NOT_FOUND", "index": 1, "kind": "ENVIRONMENT", "id": UUID_HIDDEN, "message": "gone"}]), 400)], expect=SRC_ERR)
case("isolation source remove 403 MANAGER hint", R + ["--source-project", UUID_PROJ_A],
     fixtures=[GET_MIXED, sources_put({"status": 403, "detail": "you need MANAGER"}, 403)], expect=SRC_ERR)
case("isolation source remove A3 403 IP_NOT_ALLOWED", R + ["--source-project", UUID_PROJ_A],
     fixtures=[GET_MIXED, sources_put({"error": "IP_NOT_ALLOWED", "message": "this address is not allowed", "client_ip": "203.0.113.7", "request_id": "r"}, 403)],
     expect=SRC_ERR)
case("isolation source remove put api error", R + ["--source-project", UUID_PROJ_A], fixtures=[GET_MIXED, err("PUT", SRC_PATH, 409)], expect=SRC_ERR)
case("isolation source remove list api error", R + ["--source-project", UUID_PROJ_A], fixtures=[err("GET", SRC_PATH)], expect=SRC_ERR)


# stage
S = [E, "stage"]
case("stage list", S + ["list"])
case("stage list --json", S + ["list", "--json"])
case("stage list empty", S + ["list"], fixtures=[{"method": "GET", "path": "/environment/env-1/deploymentStage", "body": {"results": []}}])
case("stage list --json empty", S + ["list", "--json"], fixtures=[{"method": "GET", "path": "/environment/env-1/deploymentStage", "body": {"results": []}}])
case("stage list name api error", S + ["list"], fixtures=[err("GET", "/application/app-1")])
case("stage list api error", S + ["list"], fixtures=[err("GET", "/environment/env-1/deploymentStage")])
case("stage create", S + ["create", "-n", "new"])
case("stage create --description", S + ["create", "--name", "new", "-d", "a stage"])
case("stage create api error", S + ["create", "-n", "new"], fixtures=[err("POST", "/environment/env-1/deploymentStage", 400)])
case("stage create missing --name", S + ["create"])
case("stage delete", S + ["delete", "-n", "second"])
case("stage delete unknown", S + ["delete", "-n", "nope"])
case("stage delete api error", S + ["delete", "-n", "first"], fixtures=[err("DELETE", "/deploymentStage/stage-1")])
case("stage delete list api error", S + ["delete", "-n", "first"], fixtures=[err("GET", "/environment/env-1/deploymentStage")])
case("stage edit", S + ["edit", "-n", "first", "--new-name", "premier"])
case("stage edit --new-description", S + ["edit", "-n", "first", "--new-name", "premier", "--new-description", "desc"])
case("stage edit unknown", S + ["edit", "-n", "nope", "--new-name", "x"])
case("stage edit api error", S + ["edit", "-n", "first", "--new-name", "x"], fixtures=[err("PUT", "/deploymentStage/stage-1", 400)])
case("stage edit missing --new-name", S + ["edit", "-n", "first"])
case("stage move", S + ["move", "-n", "my-cron", "-s", "first"])
case("stage move app", S + ["move", "--name", "my-app", "--stage", "second"])
case("stage move unknown service", S + ["move", "-n", "nope", "-s", "first"])
case("stage move helm (unsupported type)", S + ["move", "-n", "my-helm", "-s", "first"])
case("stage move lifecycle after helm", S + ["move", "-n", "my-lifecycle", "-s", "first"])
case("stage move unknown stage", S + ["move", "-n", "my-app", "-s", "nope"])
case("stage move api error", S + ["move", "-n", "my-app", "-s", "second"], fixtures=[err("PUT", "/deploymentStage/stage-2/service/app-1")])
case("stage move service api error", S + ["move", "-n", "my-cron", "-s", "first"], fixtures=[err("GET", "/application/app-1")])
case("stage move missing flags", S + ["move"])
case("stage skip", S + ["skip", "-n", "my-container"])
case("stage skip db", S + ["skip", "-n", "my-db"])
case("stage skip unknown", S + ["skip", "-n", "nope"])
case("stage skip api error", S + ["skip", "-n", "my-app"], fixtures=[err("PUT", "/deploymentStage/stage-1/service/app-1", 403)])
case("stage skip missing --name", S + ["skip"])
case("stage unskip", S + ["unskip", "--name", "my-db"])
case("stage unskip unknown", S + ["unskip", "--name", "my-helm"])

# env
V = [E, "env"]
PE = ["--project", "my-project", "--environment", "my-env"]
# without --sort, Go iterates over a map (random order): only one variable for those cases
ONE_VAR = [{"method": "GET", "path": "/variable", "body": {"results": VARS["results"][:1]}}]
case("env list", V + ["list"] + PE, fixtures=ONE_VAR)
case("env list --sort", V + ["list", "--sort"] + PE)
case("env list --show-values --sort", V + ["list", "--show-values", "--sort"] + PE)
case("env list --pretty-print", V + ["list", "--pretty-print"] + PE, fixtures=ONE_VAR)
case("env list --pretty-print --sort", V + ["list", "--pretty-print", "--sort"] + PE)
case("env list --json", V + ["list", "--json"] + PE, fixtures=ONE_VAR)
case("env list --json --sort", V + ["list", "--json", "--sort"] + PE)
case("env list empty", V + ["list"] + PE, fixtures=[{"method": "GET", "path": "/variable", "body": {"results": []}}])
case("env list api error", V + ["list"] + PE, fixtures=[err("GET", "/variable")])
case("env list unknown environment", V + ["list", "--project", "my-project", "--environment", "nope"])
case("env list unknown project", V + ["list", "--project", "nope", "--environment", "my-env"])
case("env list blank project (Go nil pointer panic)", V + ["list", "--project", " ", "--environment", "my-env"], ignore=["stderr"])
case("env list missing flags", V + ["list"])
case("env list projects api error", V + ["list"] + PE, fixtures=[err("GET", "/organization/org-1/project")])
case("env create", V + ["create", "-k", "NEW_KEY", "-v", "val"] + PE)
case("env create --secret --override-if-exists", V + ["create", "-k", "NEW_KEY", "-v", "val", "--secret", "--override-if-exists", "--scope", "PROJECT"] + PE)
case("env create api error", V + ["create", "-k", "NEW_KEY", "-v", "val"] + PE,
     fixtures=[err("POST", "/variable", 409, {"status": 409, "detail": "key FOO already exists at PROJECT scope"})])
case("env create missing --value", V + ["create", "-k", "NEW_KEY"] + PE)
case("env update", V + ["update", "-k", "FOO", "-v", "new"] + PE)
case("env update unknown key", V + ["update", "-k", "NOPE", "-v", "new"] + PE)
case("env update api error", V + ["update", "-k", "FOO", "-v", "new"] + PE, fixtures=[err("PUT", "/variable/var-1")])
case("env delete", V + ["delete", "-k", "FOO"] + PE)
case("env delete unknown key", V + ["delete", "-k", "NOPE"] + PE)
case("env delete api error", V + ["delete", "-k", "FOO"] + PE, fixtures=[err("DELETE", "/variable/var-1", 404)])
case("env alias create", V + ["alias", "create", "-k", "FOO", "--alias", "FOO2"] + PE)
case("env alias create --scope PROJECT", V + ["alias", "create", "-k", "FOO", "--alias", "FOO2", "--scope", "PROJECT"] + PE)
case("env alias create bad scope", V + ["alias", "create", "-k", "FOO", "--alias", "FOO2", "--scope", "WEIRD"] + PE)
case("env alias create unknown key", V + ["alias", "create", "-k", "NOPE", "--alias", "FOO2"] + PE)
case("env alias create api error", V + ["alias", "create", "-k", "FOO", "--alias", "X"] + PE, fixtures=[err("POST", "/variable/var-1/alias", 400)])
case("env alias create missing --alias", V + ["alias", "create", "-k", "FOO"] + PE)
case("env override create", V + ["override", "create", "-k", "PROJ_VAR", "--value", "y"] + PE)
case("env override create unknown key", V + ["override", "create", "-k", "NOPE", "--value", "y"] + PE)
case("env override create api error", V + ["override", "create", "-k", "FOO", "--value", "y"] + PE, fixtures=[err("POST", "/variable/var-1/override")])
case("env override create missing --value", V + ["override", "create", "-k", "FOO"] + PE)
case("env create no token", V + ["create", "-k", "A", "-v", "b"] + PE, env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})

# external-secret
XS = [E, "external-secret"]
SMFX = [{"method": "GET", "path": "/organization/org-1/cluster", "status": 200, "body": CLUSTERS_SM}]
case("external-secret create", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm"] + PE, fixtures=SMFX)
case("external-secret create --mount-path --scope", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm",
     "--mount-path", "/etc/x", "--scope", "PROJECT"] + PE, fixtures=SMFX)
case("external-secret create unknown sm", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "nope"] + PE, fixtures=SMFX)
case("external-secret create no sm in cluster", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm"] + PE)
case("external-secret create unknown project", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm",
     "--project", "nope", "--environment", "my-env"], fixtures=SMFX)
case("external-secret create blank project", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm",
     "--project", " ", "--environment", "my-env"], fixtures=SMFX)
case("external-secret create unknown environment", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm",
     "--project", "my-project", "--environment", "nope"], fixtures=SMFX)
case("external-secret create api error", XS + ["create", "-k", "EXT2", "-r", "arn:x", "--secret-manager-access-name", "my-sm"] + PE,
     fixtures=SMFX + [err("POST", "/variable", 400, {"detail": "bad reference"})])
case("external-secret create missing flags", XS + ["create"] + PE)
case("external-secret update", XS + ["update", "-k", "EXT", "-r", "arn:y", "--secret-manager-access-name", "my-sm"] + PE, fixtures=SMFX)
case("external-secret update unknown key", XS + ["update", "-k", "NOPE", "-r", "arn:y", "--secret-manager-access-name", "my-sm"] + PE, fixtures=SMFX)
case("external-secret update no sm name", XS + ["update", "-k", "EXT", "-r", "arn:y"] + PE, fixtures=SMFX)
case("external-secret update api error", XS + ["update", "-k", "EXT", "--secret-manager-access-name", "my-sm"] + PE,
     fixtures=SMFX + [err("PUT", "/variable/var-3")])
case("external-secret update env api error", XS + ["update", "-k", "EXT", "--secret-manager-access-name", "my-sm"] + PE,
     fixtures=SMFX + [err("GET", "/environment/env-1", 404)])
case("external-secret delete", XS + ["delete", "-k", "EXT"] + PE)
case("external-secret delete unknown key", XS + ["delete", "-k", "NOPE"] + PE)
case("external-secret delete unknown project", XS + ["delete", "-k", "EXT", "--project", "nope", "--environment", "my-env"])
case("external-secret delete missing --key", XS + ["delete"] + PE)

json.dump({"fixtures": FIXTURES, "cases": cases}, open(OUT, "w"), indent=1)
print(len(cases), "cases")
