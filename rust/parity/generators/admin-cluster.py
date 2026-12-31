#!/usr/bin/env python3
"""Generates parity/scenarios/admin-cluster.json.

Usage: python3 parity/generators/admin-cluster.py [OUTPUT.json]   (default output next to the scenarios, from any working directory;
an explicit OUTPUT.json is relative to the current working directory)
"""
import os
import sys

PARITY = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))  # rust/parity
RUST = os.path.dirname(PARITY)
import json
OUT = sys.argv[1] if len(sys.argv) > 1 else os.path.join(PARITY, "scenarios", "admin-cluster.json")

def fx(method, path, status=200, body=None, **kw):
    r = {"method": method, "path": path, "status": status}
    if body is not None:
        r["body"] = body
    r.update(kw)
    return r

def details(cid, name, org, orgname, ctype, prod, status, **kw):
    d = {"organization_id": org, "organization_name": orgname, "organization_plan": "TEAM", "cluster_id": cid,
         "cluster_name": name, "cluster_type": ctype, "cluster_created_at": "2024-01-01T00:00:00Z",
         "cluster_last_deployed_at": "2024-02-01T00:00:00Z", "cluster_k8s_version": "1.30", "mode": "MANAGED",
         "is_production": prod, "current_status": status, "has_karpenter": False, "has_pending_update": False,
         "has_metrics_feature": True}
    d.update(kw)
    return d

ELIGIBLE = {"results": [
    details("c-1", "alpha", "org-1", "my-org", "AWS", True, "DEPLOYED"),
    details("c-2", "beta", "org-1", "my-org", "GCP", False, "DEPLOYED", has_karpenter=True),
    details("c-3", "gamma", "org-2", "other-org", "AWS", False, "STOPPED", cluster_k8s_version="1.29"),
]}

def cstatus(cid, status):
    return {"cluster_id": cid, "status": status, "is_deployed": True, "reason": "UNSPECIFIED"}

def op(org, cid, name, runtime, status, connected=True, attached=True, kind="SELF_MANAGED", **kw):
    d = {"organization_id": org, "cluster_id": cid, "cluster_name": name, "cluster_kind": kind, "attached": attached,
         "connected": connected, "reported_runtime": runtime, "status": status}
    d.update(kw)
    return d

FLEET = {"results": [
    op("org-1", "op-1", "k8s-current", "KUBERNETES", "CURRENT", last_heartbeat="2026-08-18T12:28:46.120Z",
       reported_image_version="v1", desired_image_version="v1", reported_chart_version="0.1.0", desired_chart_version="0.1.0"),
    op("org-1", "op-2", "docker-old", "DOCKER", "OUTDATED_IMAGE", kind="EKS_ANYWHERE", last_heartbeat="2026-08-18T14:28:46+02:00",
       reported_image_version="v1", desired_image_version="v2", desired_chart_version=None),
    op("org-2", "op-3", "k8s-old-chart", "KUBERNETES", "OUTDATED_CHART", reported_image_version="v2",
       desired_image_version="v2", reported_chart_version="0.1.0", desired_chart_version="0.2.0", extra_field={"a": 1}),
    op("org-1", "op-4", "detached", "UNKNOWN", "NOT_ATTACHED", connected=False, attached=False),
    op("org-3", "op-5", "lost", "UNKNOWN", "DISCONNECTED", connected=False, last_heartbeat=None),
]}
FLEET_UPDATED = {"results": [op("org-1", "op-2", "docker-old", "DOCKER", "CURRENT", kind="EKS_ANYWHERE",
                                 reported_image_version="v2", desired_image_version="v2")]}

def history(cid, exec_id, status):
    return {"page": 1, "page_size": 10, "results": [{
        "identifier": {"deployment_id": "d-1", "cluster_id": cid, "execution_id": exec_id},
        "auditing_data": {"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"},
        "status": status, "action_status": "SUCCESS", "trigger_action": "DEPLOY", "operation": "", "is_dry_run": False, "reason": ""}]}

def full_cluster(**kw):
    c = {"id": "cluster-1", "created_at": "2024-05-01T10:00:00.123456Z", "organization": {"id": "org-1"}, "name": "my-cluster",
         "region": "us-east-2", "cloud_provider": "AWS", "kubernetes": "MANAGED", "max_running_nodes": 10,
         "metrics_parameters": {"enabled": True, "configuration": {"kind": "MANAGED_BY_QOVERY", "resource_profile": "LOW", "high_availability": True}},
         "keda": {"enabled": True, "resource_profile": "NORMAL", "availability_profile": "NORMAL"}}
    c.update(kw)
    return c

def clusters(*cs):
    return {"results": list(cs)}

PROFILE_CLUSTER = full_cluster()
SAVED = full_cluster(metrics_parameters={"enabled": True, "configuration": {"kind": "MANAGED_BY_QOVERY", "resource_profile": "NORMAL", "high_availability": True}})
NO_KEDA = full_cluster(keda={"enabled": False})

NOPATH = {"PATH": "/nonexistent"}
cases = []
def case(name, args, **kw):
    c = {"name": name, "args": args}
    c.update(kw)
    cases.append(c)

A = ["admin"]
C = A + ["cluster"]
# --- cluster group
case("cluster group", C)
case("cluster group with args", C + ["foo"])
case("cluster list", C + ["list"])
case("cluster list filter type", C + ["list", "-f", "ClusterType=AWS"])
case("cluster list filters and", C + ["list", "-f", "IsProduction=false", "-f", "CurrentStatus=DEPLOYED"])
case("cluster list filter bool karpenter", C + ["list", "--filters", "HasKarpenter=true"])
case("cluster list filter OR (comma values)", C + ["list", "-f", "ClusterType=AWS,GCP"])
case("cluster list filter no match", C + ["list", "-f", "ClusterName=nope"])
case("cluster list unknown filter (random key order in Go)", C + ["list", "-f", "Foo=bar"], ignore=["stdout"])
case("cluster list no ADMIN_URL", C + ["list"], env={"ADMIN_URL": ""})
case("cluster list api error", C + ["list"], fixtures=[fx("GET", "/listClustersEligibleToUpdate", 500, {"message": "boom"})])
case("cluster list no token", C + ["list"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
case("cluster list connection refused", C + ["list"], env={"ADMIN_URL": "http://127.0.0.1:1"})
case("cluster list bad filter format", C + ["list", "-f", "nope"])
# deploy
ST1 = [fx("GET", "/organization/org-1/cluster/c-1/status", body=cstatus("c-1", "DEPLOYED"))]
case("cluster deploy refused", C + ["deploy", "-f", "ClusterId=c-1"], stdin="no\n", fixtures=ST1)
case("cluster deploy prompt eof", C + ["deploy", "-f", "ClusterId=c-1"], fixtures=ST1)
case("cluster deploy dry run", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/deploy/c-1", 200, {})])
case("cluster deploy confirmed", C + ["deploy", "-r", "0", "-y", "-f", "ClusterId=c-1"], stdin="yes\n",
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", responses=[{"status": 200, "body": cstatus("c-1", "DEPLOYED")}, {"status": 200, "body": cstatus("c-1", "DEPLOYMENT_ERROR")}]),
               fx("POST", "/cluster/deploy/c-1", 200, {})])
case("cluster deploy upgrade", C + ["deploy", "-c", "-r", "0", "-y", "-k", "1.31", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/c-1/upgrade", 200, cstatus("c-1", "DEPLOYING"))])
case("cluster deploy upgrade 401 env token", C + ["deploy", "-c", "-r", "0", "-y", "-k", "1.31", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/c-1/upgrade", 401, {})],
     expect={"stdout_contains": "is rejected (401 Unauthorized)",
             "requests": ["GET /listClustersEligibleToUpdate", "GET /organization/org-1/cluster/c-1/status",
                          "POST /cluster/c-1/upgrade"]})
case("cluster deploy upgrade dry run", C + ["deploy", "-c", "-r", "0", "-k", "1.31", "-f", "ClusterId=c-1"], fixtures=ST1)
case("cluster deploy pending cluster", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", body=cstatus("c-1", "DEPLOYING"))])
case("cluster deploy request error", C + ["deploy", "-c", "-r", "0", "-y", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/deploy/c-1", 500, {"message": "boom"})])
case("cluster deploy status error", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 404, {"message": "nope"})])
case("cluster deploy status missing property", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 200, {"cluster_id": "c-1", "status": "DEPLOYED"})])
case("cluster deploy status 401 env token", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 401, {})])
case("cluster deploy two batches", C + ["deploy", "-r", "0", "-n", "1", "-f", "OrganizationId=org-1"], stdin="yes\nno\n",
     fixtures=ST1 + [fx("GET", "/organization/org-1/cluster/c-2/status", body=cstatus("c-2", "DEPLOYED")), fx("POST", "/cluster/deploy/c-1", 200, {})])
case("cluster deploy on the fly", C + ["deploy", "-c", "-r", "0", "-n", "0", "-e", "on-the-fly", "-f", "OrganizationId=org-1"],
     fixtures=ST1 + [fx("GET", "/organization/org-1/cluster/c-2/status", body=cstatus("c-2", "STOPPED")), fx("POST", "/cluster/deploy/c-1", 200, {}), fx("POST", "/cluster/deploy/c-2", 200, {})])
# a cluster that can't be started or read ends on its own: the run goes on, and the cluster is listed without a result
ST2 = [fx("GET", "/organization/org-1/cluster/c-2/status", body=cstatus("c-2", "DEPLOYED"))]
LIST = "GET /listClustersEligibleToUpdate"
def status_req(cid):
    return "GET /organization/org-1/cluster/%s/status" % cid
def deploy_req(cid):
    return "POST /cluster/deploy/%s" % cid
case("cluster deploy trigger refused", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/deploy/c-1", 400, {"message": "bad request"})],
     expect={"exit": 0, "stdout_contains": "[Organization 'my-org' - Cluster 'alpha'] - Error on deploy: could not deploy cluster : 400 Bad Request.",
             "requests": [LIST, status_req("c-1"), deploy_req("c-1")]})
case("cluster deploy every cluster refused", C + ["deploy", "-c", "-r", "0", "-f", "OrganizationId=org-1"],
     fixtures=ST1 + ST2 + [fx("POST", "/cluster/deploy/c-1", 400, {"message": "bad request"}), fx("POST", "/cluster/deploy/c-2", 404, {"message": "not found"})],
     expect={"exit": 0, "stdout_contains": ["No more deployment to process\n2 clusters without a deployment result:\n",
                                            "TRIGGER_REFUSED", "TRIGGER_REFUSED", "\n2 clusters deployed:\n"],
             "requests": [LIST, status_req("c-1"), deploy_req("c-1"), status_req("c-2"), deploy_req("c-2")]})
# a 5xx on the start may come from a gateway in front of a deployment q-core started: not confirmed, never sent again
case("cluster deploy start 5xx not confirmed", C + ["deploy", "-c", "-r", "0", "-f", "OrganizationId=org-1"],
     fixtures=ST1 + ST2 + [fx("POST", "/cluster/deploy/c-1", 502, body_raw="bad gateway"), fx("POST", "/cluster/deploy/c-2", 504, body_raw="gateway timeout")],
     expect={"exit": 0, "stdout_contains": [
         "[Organization 'my-org' - Cluster 'alpha'] - Start not confirmed: could not deploy cluster : 502 Bad Gateway. bad gateway; it may run server-side, not started again\n",
         "[Organization 'my-org' - Cluster 'beta'] - Start not confirmed: could not deploy cluster : 504 Gateway Timeout. gateway timeout; it may run server-side, not started again\n",
         "No more deployment to process\n2 clusters without a deployment result:\n", "START_UNCONFIRMED", "START_UNCONFIRMED", "\n2 clusters deployed:\n"],
             "requests": [LIST, status_req("c-1"), deploy_req("c-1"), status_req("c-2"), deploy_req("c-2")]})
case("cluster deploy start 404 refused", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/deploy/c-1", 404, {"message": "not found"})],
     expect={"exit": 0, "stdout_contains": ["[Organization 'my-org' - Cluster 'alpha'] - Error on deploy: could not deploy cluster : 404 Not Found.", "TRIGGER_REFUSED"],
             "requests": [LIST, status_req("c-1"), deploy_req("c-1")]})
for status, reason, end in [(502, "Bad Gateway", "START_UNCONFIRMED"), (504, "Gateway Timeout", "START_UNCONFIRMED"), (400, "Bad Request", "TRIGGER_REFUSED")]:
    line = ("Start not confirmed: %d %s; it may run server-side" if end == "START_UNCONFIRMED" else "Error on deploy: %d %s ") % (status, reason)
    case("cluster deploy upgrade %d" % status, C + ["deploy", "-c", "-r", "0", "-y", "-k", "1.31", "-f", "ClusterId=c-1"],
         fixtures=ST1 + [fx("POST", "/cluster/c-1/upgrade", status, {"message": "boom"})],
         expect={"exit": 0, "stdout_contains": ["[Organization 'my-org' - Cluster 'alpha'] - " + line, end],
                 "requests": [LIST, status_req("c-1"), "POST /cluster/c-1/upgrade"]})
case("cluster deploy status 500 while polling", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", responses=[
         {"status": 200, "body": cstatus("c-1", "DEPLOYED")}, {"status": 500, "body": {"message": "boom"}},
         {"status": 200, "body": cstatus("c-1", "DEPLOYED")}]), fx("POST", "/cluster/deploy/c-1", 200, {})],
     expect={"exit": 0, "stdout_contains": "[Organization 'my-org' - Cluster 'alpha'] - Cannot read the cluster status, trying again at the next check: 500 Internal Server Error\nChecking clusters' status in 0 seconds\n[Organization 'my-org' - Cluster 'alpha'] - Cluster deployed with 'DEPLOYED' status \n",
             "requests": [LIST, status_req("c-1"), deploy_req("c-1"), status_req("c-1"), status_req("c-1")]})
case("cluster deploy status 204 while polling", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", responses=[
         {"status": 200, "body": cstatus("c-1", "DEPLOYED")}, {"status": 204}, {"status": 200, "body": cstatus("c-1", "DEPLOYED")}]),
               fx("POST", "/cluster/deploy/c-1", 200, {})],
     expect={"exit": 0, "stdout_contains": "Cannot read the cluster status, trying again at the next check: unexpected status 204 No Content\n",
             "requests": [LIST, status_req("c-1"), deploy_req("c-1"), status_req("c-1"), status_req("c-1")]})
case("cluster deploy status 500 before the start", C + ["deploy", "-c", "-r", "0", "-f", "OrganizationId=org-1"],
     fixtures=ST2 + [fx("GET", "/organization/org-1/cluster/c-1/status", 500, {"message": "boom"}), fx("POST", "/cluster/deploy/c-2", 200, {})],
     expect={"exit": 0, "stdout_contains": "[Organization 'my-org' - Cluster 'alpha'] - Not started: cannot read the cluster status: 500 Internal Server Error\n",
             "requests": [LIST, status_req("c-1"), status_req("c-2"), deploy_req("c-2"), status_req("c-2")]})
case("cluster deploy status 204 before the start", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 204)],
     expect={"exit": 0, "stdout_contains": "Not started: cannot read the cluster status: unexpected status 204 No Content\n",
             "requests": [LIST, status_req("c-1")]})
case("cluster deploy status empty before the start", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"],
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 200)],
     expect={"exit": 0, "stdout_contains": "Not started: cannot read the cluster status: empty response body\n",
             "requests": [LIST, status_req("c-1")]})
case("cluster deploy two clusters end in the same check", C + ["deploy", "-c", "-r", "0", "-f", "OrganizationId=org-1"],
     fixtures=ST1 + [fx("GET", "/organization/org-1/cluster/c-2/status", responses=[
         {"status": 200, "body": cstatus("c-2", "DEPLOYED")}, {"status": 200, "body": cstatus("c-2", "DEPLOYMENT_ERROR")}]),
               fx("POST", "/cluster/deploy/c-1", 200, {}), fx("POST", "/cluster/deploy/c-2", 200, {})],
     expect={"exit": 0, "stdout_contains": "[Organization 'my-org' - Cluster 'alpha'] - Cluster deployed with 'DEPLOYED' status \n[Organization 'my-org' - Cluster 'beta'] - Cluster deployed with 'DEPLOYMENT_ERROR' status \n",
             "requests": [LIST, status_req("c-1"), deploy_req("c-1"), status_req("c-2"), deploy_req("c-2"), status_req("c-1"), status_req("c-2")]})
# an upgrade accepted with a body that doesn't decode has started: it is polled, not refused
case("cluster deploy upgrade body not decoded", C + ["deploy", "-c", "-r", "0", "-y", "-k", "1.31", "-f", "ClusterId=c-1"],
     fixtures=ST1 + [fx("POST", "/cluster/c-1/upgrade", 200, body_raw="x")],
     expect={"exit": 0, "stdout_contains": "/cluster/c-1/cluster-logs\nChecking clusters' status in 0 seconds\n[Organization 'my-org' - Cluster 'alpha'] - Cluster deployed with 'DEPLOYED' status \n",
             "requests": [LIST, status_req("c-1"), "POST /cluster/c-1/upgrade", status_req("c-1")]})
# the stored token stops validating (GET /organization) between the start of the run and the deploy request
ORGS = {"results": [{"id": "org-1", "created_at": "2024-05-01T10:00:00.123456Z", "name": "my-org", "plan": "TEAM"}]}
def orgs_failing_at(n):
    return fx("GET", "/organization", responses=[{"status": 200, "body": ORGS}] * (n - 1) + [{"status": 500, "body": {"message": "boom"}}])
# a status read gets a 401 and the client can't be fetched again after it: the command stops, before the start or while polling
case("cluster deploy token error on the read before the start", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"], env={"QOVERY_CLI_ACCESS_TOKEN": ""},
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", 401, {}), orgs_failing_at(5)],
     expect={"exit": 1, "stdout_contains": "could not validate the access token: 500 Internal Server Error",
             "requests": ["GET /organization", "GET /organization", LIST, "GET /organization", status_req("c-1"), "GET /organization", "GET /organization"]})
case("cluster deploy token error on a read while polling", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"], env={"QOVERY_CLI_ACCESS_TOKEN": ""},
     fixtures=[fx("GET", "/organization/org-1/cluster/c-1/status", responses=[{"status": 200, "body": cstatus("c-1", "DEPLOYED")}, {"status": 401, "body": {}}]),
               fx("POST", "/cluster/deploy/c-1", 200, {}), orgs_failing_at(6)],
     expect={"exit": 1, "stdout_contains": "could not validate the access token: 500 Internal Server Error",
             "requests": ["GET /organization", "GET /organization", LIST, "GET /organization", status_req("c-1"), "GET /organization", deploy_req("c-1"),
                          status_req("c-1"), "GET /organization", "GET /organization"]})
case("cluster deploy token error in the loop", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=c-1"], env={"QOVERY_CLI_ACCESS_TOKEN": ""},
     fixtures=ST1 + [orgs_failing_at(4), fx("POST", "/cluster/deploy/c-1", 200, {})],
     expect={"exit": 1, "stdout_contains": "could not validate the access token: 500 Internal Server Error",
             "requests": ["GET /organization", "GET /organization", LIST, "GET /organization", status_req("c-1"), "GET /organization"]})
case("cluster deploy too many parallel runs", C + ["deploy", "-n", "25", "-f", "ClusterId=c-1"])
case("cluster deploy no cluster", C + ["deploy", "-c", "-r", "0", "-f", "ClusterId=none"])
case("cluster deploy unknown filter", C + ["deploy", "-f", "Nope=x"], ignore=["stdout"])
case("cluster deploy no token", C + ["deploy"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
# operator
O = C + ["operator"]
case("operator group", O)
case("operator group args", O + ["typo"])
case("operator list", O + ["list"])
case("operator list json", O + ["list", "--json"])
case("operator list outdated", O + ["list", "--outdated"])
case("operator list filters", O + ["list", "-f", "Connected=TRUE", "-f", "Runtime=KUBERNETES"])
case("operator list filter kind", O + ["list", "-f", "ClusterKind=EKS_ANYWHERE", "--json"])
case("operator list invalid value", O + ["list", "-f", "Runtime=docker"])
case("operator list invalid connected", O + ["list", "-f", "Connected=yes"])
case("operator list unknown key", O + ["list", "-f", "CurrentStatus=DEPLOYED"])
case("operator list api error", O + ["list"], fixtures=[fx("GET", "/operator/clusters", 503, body_raw="maintenance  \n")])
case("operator list missing results", O + ["list"], fixtures=[fx("GET", "/operator/clusters", 200, {})])
case("operator list invalid enum", O + ["list"], fixtures=[fx("GET", "/operator/clusters", 200, {"results": [op("o", "c", "n", "PODMAN", "CURRENT")]})])
case("operator list filter OR (comma values)", O + ["list", "-f", "Status=CURRENT,OUTDATED_CHART"])
case("operator list empty json", O + ["list", "--json", "-f", "ClusterId=none"])
case("operator list no ADMIN_URL", O + ["list"], env={"ADMIN_URL": ""})
case("operator update dry run", O + ["update"])
case("operator update explicit versions", O + ["update", "--image-version", "v3.0.0", "--chart-version", "0.3.0"])
case("operator update bad parallel", O + ["update", "-n", "0"])
case("operator update bad refresh", O + ["update", "-r", "200"])
case("operator update zero timeout", O + ["update", "--timeout", "0s"])
case("operator update negative timeout", O + ["update", "--timeout=-5m"])
case("operator update bad filter", O + ["update", "-f", "Status=OLD"])
case("operator update nothing to do", O + ["update", "-f", "ClusterId=op-1"])
case("operator update refused", O + ["update", "-y"], stdin="no\n")
case("operator update fleet 401", O + ["update"], fixtures=[fx("GET", "/operator/clusters", 401, {"message": "unauthorized"})])
case("operator update run", O + ["update", "-y", "-c", "-r", "5", "-f", "ClusterId=op-2"], timeout=40,
     fixtures=[fx("GET", "/operator/clusters", responses=[{"status": 200, "body": FLEET}, {"status": 200, "body": FLEET_UPDATED}]),
               fx("POST", "/cluster/operator/update/op-2", 202, {"execution_id": "exec-1", "image_version": "v2", "chart_version": None}),
               fx("GET", "/organization/org-1/cluster/op-2/deploymentHistoryV2", body=history("op-2", "exec-1", "DEPLOYED"))])
case("operator update run failed execution", O + ["update", "-y", "-c", "-r", "5", "-f", "ClusterId=op-2"], timeout=40,
     fixtures=[fx("POST", "/cluster/operator/update/op-2", 202, {"execution_id": "exec-1", "image_version": "v2"}),
               fx("GET", "/organization/org-1/cluster/op-2/deploymentHistoryV2", body=history("op-2", "exec-1", "DEPLOYMENT_ERROR"))])
case("operator update request rejected", O + ["update", "-y", "-c"],
     fixtures=[fx("POST", "/cluster/operator/update/op-2", 412, body_raw="operator is disconnected")])
# force-status
FS_ID = "11111111-1111-1111-1111-111111111111"
FS_PATH = "/cluster/" + FS_ID + "/forceStatus"
FS = C + ["force-status", "--cluster-id", FS_ID]
PROBLEM = {"Content-Type": "application/problem+json"}

def fs_preview(**kw):
    p = {"cluster_id": FS_ID, "cluster_name": "production", "organization_id": "22222222-2222-2222-2222-222222222222",
         "organization_name": "my-org", "deployment_id": "33333333-3333-3333-3333-333333333333",
         "current_status": "DEPLOYING", "desired_status": "RUNNING", "is_dry_run": False, "operation": "CLUSTER",
         "is_cluster_deployed": True, "dispatched": True, "last_activity_at": "2026-12-29T07:00:00Z",
         "allowed_after": "2026-12-29T08:10:00Z", "would_write": "FAILED", "replay_steps": [], "refusals": []}
    p.update(kw)
    return p

def fs_result(written, steps=()):
    return {"cluster_id": FS_ID, "organization_id": "22222222-2222-2222-2222-222222222222",
            "deployment_id": "33333333-3333-3333-3333-333333333333", "previous_status": "DEPLOYING",
            "status_written": written, "replayed_steps": list(steps)}

def fs_problem(status, title, detail):
    return {"type": "about:blank", "title": title, "status": status, "detail": detail, "instance": "/admin" + FS_PATH}

def fs_get(status, body=None, query_status="FAILED", **kw):
    return fx("GET", FS_PATH, status, body, query={"status": query_status}, **kw)

FS_NO_CALL = {"exit": 1, "requests": []}
FS_GET_ONLY = ["GET " + FS_PATH]
FS_GET_POST = ["GET " + FS_PATH, "POST " + FS_PATH]
FS_REASON = 'engine pod "OOM" <killed> & never finished, déploiement bloqué 🚀'
case("force-status help", C + ["force-status", "--help"])
case("force-status missing flags", C + ["force-status"])
case("force-status args", FS + ["--status", "FAILED", "--reason", "x", "extra"])
case("force-status bad uuid", C + ["force-status", "--cluster-id", "cluster-1", "--status", "FAILED", "--reason", "stuck"], expect=FS_NO_CALL)
case("force-status uuid with a path", C + ["force-status", "--cluster-id", FS_ID + "/../x", "--status", "FAILED", "--reason", "stuck"], expect=FS_NO_CALL)
case("force-status bad status", FS + ["--status", "failed", "--reason", "stuck"], expect=FS_NO_CALL)
case("force-status empty reason", FS + ["--status", "FAILED", "--reason", ""], expect=FS_NO_CALL)
case("force-status blank reason", FS + ["--status", "RUNNING", "--reason", "  \t "], expect=FS_NO_CALL)
case("force-status long reason in UTF-16 units", FS + ["--status", "FAILED", "--reason", "🚀" * 251],
     expect={"exit": 1, "stdout_contains": "--reason is too long: 502 characters, at most 500", "requests": []})
case("force-status longest reason in UTF-16 units", FS + ["--status", "FAILED", "--reason", "🚀" * 250], stdin="no\n",
     fixtures=[fs_get(200, fs_preview())], expect={"exit": 0, "requests": FS_GET_ONLY})
case("force-status long reason", FS + ["--status", "FAILED", "--reason", "é" * 501], expect=FS_NO_CALL)
FS_HIDDEN_REASON = {**FS_NO_CALL, "stdout_contains": "--reason must be one line, without control or hidden characters\n"}
case("force-status multi-line reason", FS + ["--status", "FAILED", "--reason", "first line\nsecond line"], expect=FS_HIDDEN_REASON)
case("force-status carriage return in reason", FS + ["--status", "FAILED", "--reason", "first\rsecond"], expect=FS_HIDDEN_REASON)
case("force-status escape in reason", FS + ["--status", "FAILED", "--reason", "red \x1b[31mtext"], expect=FS_HIDDEN_REASON)
for name, char in [("tab", "\t"), ("delete", "\x7f"), ("C1 control", "\u009b"), ("zero-width space", "\u200b"), ("bidi override", "\u202e"),
                   ("word joiner", "\u2060"), ("bidi isolate", "\u2066"), ("byte order mark", "\ufeff")]:
    case("force-status " + name + " in reason", FS + ["--status", "FAILED", "--reason", "stuck" + char + "cluster"], expect=FS_HIDDEN_REASON)
case("force-status refused", FS + ["--status", "RUNNING", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(would_write="RUNNING", replay_steps=["RELEASE_QUEUED_DEPLOYMENTS"], refusals=[
         {"code": "RECENT_ACTIVITY", "message": "The latest deployment 3333... was active at 2026-12-29T07:55:00Z and may still be running: force its status after 2026-12-29T09:05:00Z."},
         {"code": "RUNNING_NOT_DEPLOYING", "message": "The latest deployment is not deploying."}]), query_status="RUNNING")],
     expect={"exit": 1, "stdout_contains": "- RECENT_ACTIVITY: The latest deployment", "requests": FS_GET_ONLY})
case("force-status confirmation refused", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="no\n",
     fixtures=[fs_get(200, fs_preview())], expect={"exit": 0, "requests": FS_GET_ONLY})
case("force-status prompt eof", FS + ["--status", "FAILED", "--reason", "stuck"],
     fixtures=[fs_get(200, fs_preview())], expect={"exit": 1, "requests": FS_GET_ONLY})
case("force-status failed", FS + ["--status", "FAILED", "--reason", "  " + FS_REASON + " "], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 200, fs_result("FAILED"))],
     expect={"exit": 0, "stdout_contains": "Next step: qovery admin cluster deploy -f ClusterId=" + FS_ID + " -f CurrentStatus=DEPLOYMENT_ERROR",
             "requests": FS_GET_POST})
case("force-status failed never deployed", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(is_cluster_deployed=False, dispatched=False, operation=None, current_status="WAITING_RUNNING")),
               fx("POST", FS_PATH, 200, fs_result("FAILED"))],
     expect={"exit": 0, "stdout_contains": "delete-cluster-undeployed-in-error", "requests": FS_GET_POST})
FS_STOP_NEXT = "Next step: stop the cluster again, from the Console. Don't deploy it: its last run was a stop.\n"
FS_DELETE_NEXT = "Next step: delete the cluster again, from the Console. Don't deploy it: its last run was a delete.\n"
case("force-status failed stop error", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(desired_status="STOPPED", current_status="STOPPING", would_write="STOP_ERROR")),
               fx("POST", FS_PATH, 200, fs_result("STOP_ERROR"))],
     expect={"exit": 0, "stdout_contains": "Steps run: none\n" + FS_STOP_NEXT, "requests": FS_GET_POST})
case("force-status failed stop error queued deployments not released", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(desired_status="STOPPED", current_status="STOPPING", would_write="STOP_ERROR", replay_steps=["RELEASE_QUEUED_DEPLOYMENTS"])),
               fx("POST", FS_PATH, 200, fs_result("STOP_ERROR"))],
     expect={"exit": 0, "stdout_contains": "Steps run: none\nWarning: the queued environment deployments of this cluster were not released.\n" + FS_STOP_NEXT,
             "requests": FS_GET_POST})
case("force-status failed delete error", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(desired_status="DELETED", current_status="DELETING", would_write="DELETE_ERROR")),
               fx("POST", FS_PATH, 200, fs_result("DELETE_ERROR"))],
     expect={"exit": 0, "stdout_contains": "Steps run: none\n" + FS_DELETE_NEXT, "requests": FS_GET_POST})
case("force-status hidden characters in names", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="no\n",
     fixtures=[fs_get(200, fs_preview(cluster_name="prod\x1b[2Juc\u202etion\u200b", organization_name="my\x07-org\u009b\u2066\ufeff"))],
     expect={"exit": 0, "stdout_contains": "Cluster:             prod[2Juction (" + FS_ID + ")\nOrganization:        my-org (", "requests": FS_GET_ONLY})
case("force-status hidden characters in refusals", FS + ["--status", "RUNNING", "--reason", "stuck"],
     fixtures=[fs_get(200, fs_preview(refusals=[{"code": "RECENT_\u200bACTIVITY", "message": "still\x1b[31m run\u2060ning\u2069"}]), query_status="RUNNING")],
     expect={"exit": 1, "stdout_contains": "- RECENT_ACTIVITY: still[31m running\n", "requests": FS_GET_ONLY})
# json.dumps escapes each surrogate as \uXXXX: a lone one, then a valid pair, then a low one before a high one
case("force-status surrogate escapes in names", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="no\n",
     fixtures=[fs_get(200, fs_preview(cluster_name="prod\ud800uction \U0001F680 \udc00\ud800"))],
     expect={"exit": 0, "stdout_contains": "Cluster:             prod\ufffduction \U0001F680 \ufffd\ufffd (" + FS_ID + ")\n",
             "requests": FS_GET_ONLY})
case("force-status surrogate escape in an error", FS + ["--status", "FAILED", "--reason", "stuck"],
     fixtures=[fs_get(404, fs_problem(404, "Not Found", "Cluster \ud800 not found"), headers=PROBLEM)],
     expect={"exit": 1, "stdout_contains": "force-status preview API returned 404 Not Found: Cluster \ufffd not found\n", "requests": FS_GET_ONLY})
case("force-status running", FS + ["--status", "RUNNING", "--reason", "engine logs show the deployment succeeded"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(would_write="RUNNING", replay_steps=["RELEASE_QUEUED_DEPLOYMENTS"], is_dry_run=True), query_status="RUNNING"),
               fx("POST", FS_PATH, 200, fs_result("RUNNING", ["RELEASE_QUEUED_DEPLOYMENTS"]))],
     expect={"exit": 0, "stdout_contains": "Next step: qovery admin cluster deploy -f ClusterId=" + FS_ID + " -f CurrentStatus=DEPLOYED --disable-dry-run\n", "requests": FS_GET_POST})
case("force-status queued deployments not released", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(replay_steps=["RELEASE_QUEUED_DEPLOYMENTS"])), fx("POST", FS_PATH, 200, fs_result("FAILED"))],
     expect={"exit": 0, "stdout_contains": "Warning: the queued environment deployments of this cluster were not released. Deploying the cluster (next step) releases them.\n", "requests": FS_GET_POST})
case("force-status running never deployed", FS + ["--status", "RUNNING", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(is_cluster_deployed=False, would_write=None, refusals=[
         {"code": "RUNNING_NEVER_DEPLOYED", "message": "The cluster was never deployed: force FAILED instead."}]), query_status="RUNNING")],
     expect={"exit": 1, "requests": FS_GET_ONLY})
case("force-status preview 404", FS + ["--status", "FAILED", "--reason", "stuck"],
     fixtures=[fs_get(404, fs_problem(404, "Not Found", "Cluster " + FS_ID + " not found"), headers=PROBLEM)],
     expect={"exit": 1, "stdout_contains": "force-status preview API returned 404 Not Found: Cluster " + FS_ID + " not found", "requests": FS_GET_ONLY})
case("force-status preview 403", FS + ["--status", "FAILED", "--reason", "stuck"],
     fixtures=[fs_get(403, body_raw="forbidden \n")], expect={"exit": 1, "requests": FS_GET_ONLY})
case("force-status preview 401 empty body", FS + ["--status", "FAILED", "--reason", "stuck"], fixtures=[fs_get(401, body_raw="")],
     expect={"exit": 1, "stdout_contains": 'force-status preview API returned 401 Unauthorized: log in again with "qovery auth"', "requests": FS_GET_ONLY})
case("force-status preview 403 empty body", FS + ["--status", "FAILED", "--reason", "stuck"], fixtures=[fs_get(403, body_raw="")],
     expect={"exit": 1, "stdout_contains": "force-status preview API returned 403 Forbidden: this command needs a Qovery admin account", "requests": FS_GET_ONLY})
case("force-status preview 401", FS + ["--status", "FAILED", "--reason", "stuck"], fixtures=[fs_get(401, {})],
     expect={"exit": 1, "stdout_contains": "force-status preview API returned 401 Unauthorized: {}\n", "requests": FS_GET_ONLY})
for name, body, error in [
        ("array", [], "array into Go value of type cmd.forceClusterStatusPreview"),
        ("string", "text", "string into Go value of type cmd.forceClusterStatusPreview"),
        ("refusals string", fs_preview(refusals="none"),
         "string into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal"),
        ("refusal string", fs_preview(refusals=["none"]),
         "string into forceClusterStatusPreview.refusals.0 of type cmd.forceClusterStatusRefusal"),
        ("refusal code number", fs_preview(refusals=[{"code": 1}]),
         "number into Go struct field forceClusterStatusPreview.refusals.0.code of type string"),
        ("is_cluster_deployed string", fs_preview(is_cluster_deployed="false"),
         "string into Go struct field forceClusterStatusPreview.is_cluster_deployed of type bool"),
        ("cluster_name number", fs_preview(cluster_name=1),
         "number into Go struct field forceClusterStatusPreview.cluster_name of type string"),
        ("replay_steps number", fs_preview(replay_steps=[1]),
         "number into forceClusterStatusPreview.replay_steps.0 of type string")]:
    case("force-status malformed preview " + name, FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
         fixtures=[fs_get(200, body), fx("POST", FS_PATH, 200, fs_result("FAILED"))],
         expect={"exit": 1, "stdout_contains": "json: cannot unmarshal " + error + "\n", "requests": FS_GET_ONLY})
case("force-status malformed preview html", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, body_raw="<html></html>"), fx("POST", FS_PATH, 200, fs_result("FAILED"))],
     expect={"exit": 1, "stdout_contains": "invalid character '<' looking for beginning of value\n", "requests": FS_GET_ONLY})
case("force-status malformed result array", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 200, [])],
     expect={"exit": 1, "stdout_contains": "json: cannot unmarshal array into Go value of type cmd.forceClusterStatusResult\n", "requests": FS_GET_POST})
case("force-status malformed result cluster_id number", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 200, {**fs_result("FAILED"), "cluster_id": 1})],
     expect={"exit": 1, "stdout_contains": "json: cannot unmarshal number into Go struct field forceClusterStatusResult.cluster_id of type string\n",
             "requests": FS_GET_POST})
FS_BODY_LIMIT = 1 << 20
case("force-status preview of 1 MiB", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="no\n",
     fixtures=[fs_get(200, fs_preview(), leading_spaces=FS_BODY_LIMIT - len(json.dumps(fs_preview())))],
     expect={"exit": 0, "stdout_contains": "Exiting: Validation failed\n", "requests": FS_GET_ONLY})
case("force-status preview past 1 MiB", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview(), leading_spaces=FS_BODY_LIMIT), fx("POST", FS_PATH, 200, fs_result("FAILED"))],
     expect={"exit": 1, "stdout_contains": "unexpected end of JSON input\n", "requests": FS_GET_ONLY})
case("force-status result past 1 MiB", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 200, fs_result("FAILED"), leading_spaces=FS_BODY_LIMIT)],
     expect={"exit": 1, "stdout_contains": "unexpected end of JSON input\n", "requests": FS_GET_POST})
case("force-status error past 1 MiB", FS + ["--status", "FAILED", "--reason", "stuck"],
     fixtures=[fs_get(403, body_raw="denied", leading_spaces=FS_BODY_LIMIT)],
     expect={"exit": 1, "stdout_contains": "force-status preview API returned 403 Forbidden: this command needs a Qovery admin account\n", "requests": FS_GET_ONLY})
case("force-status post 400 rule", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 400, fs_problem(400, "Bad Request",
         "The latest deployment 3333... is already in the final status RUNNING: deploy the cluster instead of forcing its status."), headers=PROBLEM)],
     expect={"exit": 1, "requests": FS_GET_POST})
case("force-status post 409", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 409, fs_problem(409, "Conflict", "The deployment changed: read the preview again."), headers=PROBLEM)],
     expect={"exit": 1, "stdout_contains": "force-status API returned 409 Conflict: The deployment changed: read the preview again.", "requests": FS_GET_POST})
case("force-status post 500 without detail", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="yes\n",
     fixtures=[fs_get(200, fs_preview()), fx("POST", FS_PATH, 500, {"status": 500, "title": "Internal Server Error"}, headers=PROBLEM)],
     expect={"exit": 1, "requests": FS_GET_POST})
case("force-status no ADMIN_URL", FS + ["--status", "FAILED", "--reason", "stuck"], env={"ADMIN_URL": ""}, expect=FS_NO_CALL)
case("force-status no token", FS + ["--status", "FAILED", "--reason", "stuck"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
case("force-status connection refused", FS + ["--status", "FAILED", "--reason", "stuck"], env={"ADMIN_URL": "http://127.0.0.1:1"})
case("force-status admin url with path", FS + ["--status", "FAILED", "--reason", "stuck"], stdin="no\n", env={"ADMIN_URL": "$MOCK/admin/"},
     fixtures=[fx("GET", "/admin" + FS_PATH, 200, fs_preview(), query={"status": "FAILED"})],
     expect={"exit": 0, "requests": ["GET /admin" + FS_PATH]})
# profile
P = C + ["profile"]
PF = [fx("GET", "/organization/org-1/cluster", body=clusters(PROFILE_CLUSTER))]
T = ["--organization-id", "org-1", "--cluster-id", "cluster-1"]
case("profile group", P)
case("profile get missing flags", P + ["get"])
case("profile get", P + ["get"] + T, fixtures=PF)
case("profile get without addons", P + ["get"] + T)
case("profile get not found", P + ["get", "--organization-id", "org-1", "--cluster-id", "nope"], fixtures=PF)
case("profile get api error", P + ["get", "--organization-id", "org-9", "--cluster-id", "x"])
case("profile set nothing", P + ["set"] + T)
case("profile set invalid", P + ["set", "--keda-availability-profile", "low"] + T)
case("profile set keda disabled", P + ["set", "--keda-resource-profile", "HIGH"] + T, fixtures=[fx("GET", "/organization/org-1/cluster", body=clusters(NO_KEDA))])
case("profile set refused", P + ["set", "--observability-resource-profile", "normal"] + T, stdin="no\n", fixtures=PF)
case("profile set deploy", P + ["set", "-c", "--deploy", "--observability-resource-profile", "normal"] + T,
     fixtures=[fx("GET", "/organization/org-1/cluster", responses=[{"status": 200, "body": clusters(PROFILE_CLUSTER)}, {"status": 200, "body": clusters(PROFILE_CLUSTER)}, {"status": 200, "body": clusters(SAVED)}]),
               fx("PUT", "/organization/org-1/cluster/cluster-1", 200, SAVED), fx("POST", "/organization/org-1/cluster/cluster-1/deploy", 202, {})])
case("profile set confirmed not saved", P + ["set", "--observability-high-availability=false"] + T, stdin="yes\n",
     fixtures=PF + [fx("PUT", "/organization/org-1/cluster/cluster-1", 200, PROFILE_CLUSTER)])
case("profile set put error", P + ["set", "-c", "--keda-availability-profile", "high"] + T,
     fixtures=PF + [fx("PUT", "/organization/org-1/cluster/cluster-1", 400, {"message": "bad"})])
# status
case("status websocket error", C + ["status", "--organization-id", "org-1", "--cluster-id", "cluster-1"])
case("status no flags", C + ["status"])
# update-domain
case("update-domain no flags", C + ["update-domain"])
case("update-domain no domain", C + ["update-domain", "--cluster-id", "c-1"])
case("update-domain", C + ["update-domain", "--cluster-id", "c-1", "--domain", "new.example.com"], fixtures=[fx("PUT", "/cluster/c-1/domain", 204)])
case("update-domain error", C + ["update-domain", "--cluster-id", "c-1", "--domain", "x y"])
case("update-domain admin url with path", C + ["update-domain", "--cluster-id", "c-1", "--domain", "d"], env={"ADMIN_URL": "$MOCK/api/"}, fixtures=[fx("PUT", "/api/cluster/c-1/domain", 200)])
# update-dns-provider
D = C + ["update-dns-provider", "--cluster-id", "c-1", "--domain", "example.com"]
case("dns missing flags", C + ["update-dns-provider"])
case("dns invalid provider", D + ["--provider", "ovh"])
case("dns cloudflare missing", D + ["--provider", "cloudflare", "--cloudflare-email", "a@b.c"])
case("dns qovery missing", D + ["--provider", "qovery"])
case("dns route53 missing", D + ["--provider", "route53", "--route53-region", "eu-west-3"])
case("dns cloudflare", D + ["--provider", "cloudflare", "--cloudflare-email", "a@b.c", "--cloudflare-token", "t", "--cloudflare-proxied"], fixtures=[fx("PUT", "/cluster/c-1/updateDnsProvider", 200)])
case("dns route53", D + ["--provider", "route53", "--route53-access-key-id", "k", "--route53-secret-access-key", "s", "--route53-region", "eu-west-3", "--route53-hosted-zone-id", "z"], fixtures=[fx("PUT", "/cluster/c-1/updateDnsProvider", 204)])
case("dns route53 no zone", D + ["--provider", "route53", "--route53-access-key-id", "k", "--route53-secret-access-key", "s", "--route53-region", "eu-west-3"], fixtures=[fx("PUT", "/cluster/c-1/updateDnsProvider", 200)])
case("dns qovery error", D + ["--provider", "qovery", "--qovery-api-url", "https://dns"], fixtures=[fx("PUT", "/cluster/c-1/updateDnsProvider", 400, body_raw="bad domain")])
# kubeconfig
K = C + ["kubeconfig", "--organization-id", "org-1", "--cluster-id"]
SM = [fx("GET", "/organization/org-1/cluster", body=clusters(full_cluster(kubernetes="SELF_MANAGED")))]
case("kubeconfig not found", K + ["nope"])
case("kubeconfig managed cluster", K + ["cluster-1"])
case("kubeconfig self managed", K + ["cluster-1", "--kubeconfig", "apiVersion: v1"], fixtures=SM + [fx("PUT", "/organization/org-1/cluster/cluster-1/kubeconfig", 200)])
case("kubeconfig empty", K + ["cluster-1"], fixtures=SM)
case("kubeconfig api error", K + ["cluster-1", "--kubeconfig", "x"], fixtures=SM)
case("kubeconfig list error", C + ["kubeconfig"])
# delete-cluster-undeployed-in-error
case("delete undeployed eof", A + ["delete-cluster-undeployed-in-error"])
case("delete undeployed refused", A + ["delete-cluster-undeployed-in-error"], stdin="no\n")
case("delete undeployed", A + ["delete-cluster-undeployed-in-error"], stdin="yes\n", fixtures=[fx("POST", "/cluster/deleteNotDeployedInErrorClusters", 200, ["c-1", "c-2"])])
case("delete undeployed error", A + ["delete-cluster-undeployed-in-error"], stdin="yes\n")
case("delete undeployed empty line then yes", A + ["delete-cluster-undeployed-in-error"], stdin="\nyes\n", fixtures=[fx("POST", "/cluster/deleteNotDeployedInErrorClusters", 200, [])])
case("delete undeployed no ADMIN_URL", A + ["delete-cluster-undeployed-in-error"], stdin="yes\n", env={"ADMIN_URL": ""})
# force-delete-cluster
case("force-delete-cluster missing flag", A + ["force-delete-cluster"])
case("force-delete-cluster dry run", A + ["force-delete-cluster", "-c", "c-1"], stdin="yes\n")
case("force-delete-cluster", A + ["force-delete-cluster", "-c", "c-1", "-y"], stdin="yes\n", fixtures=[fx("DELETE", "/cluster/c-1", 200)])
case("force-delete-cluster error", A + ["force-delete-cluster", "-c", "c-1", "-y"], stdin="yes\n")
case("force-delete-cluster no token", A + ["force-delete-cluster", "-c", "c-1"], stdin="yes\n", env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
# force-delete-old-invalid-credentials-clusters
F = A + ["force-delete-old-invalid-credentials-clusters"]
case("force-delete-old dry run", F, stdin="yes\n", fixtures=[fx("POST", "/cluster/deleteOldClustersWithInvalidCredentials", 200, ["c-9"])])
case("force-delete-old", F + ["-y", "-d", "10"], stdin="yes\n", fixtures=[fx("POST", "/cluster/deleteOldClustersWithInvalidCredentials", 200, ["c-9"])])
case("force-delete-old error", F + ["-y"], stdin="yes\n")
case("force-delete-old refused", F, stdin="nope\n")
# locked
LOCKS = {"results": [
    {"cluster_id": "c-1", "owner_sub": "s", "owner_name": "Alice", "reason": "migration", "locked_at": "2026-01-02T03:04:05Z", "ttl_in_days": 3},
    {"cluster_id": "cluster-long-id", "owner_name": "Bob Builder", "reason": "x", "locked_at": "2026-01-02T03:04:05.5+02:00", "ttl_in_days": None},
]}
case("locked", A + ["locked"], fixtures=[fx("GET", "/cluster/lock", body=LOCKS)])
case("locked empty", A + ["locked"], fixtures=[fx("GET", "/cluster/lock", body={"results": []})])
case("locked error", A + ["locked"])
case("locked no ADMIN_URL", A + ["locked"], env={"ADMIN_URL": ""})
# notify
case("notify cluster", A + ["notify-users-cluster-failure", "-c", "c-1"], fixtures=[fx("POST", "/cluster/notifyFailedClustersAdmins", 200, ["c-1"])])
case("notify all", A + ["notify-users-cluster-failure"], fixtures=[fx("POST", "/cluster/notifyFailedClustersAdmins", 200, [])])
case("notify error", A + ["notify-users-cluster-failure", "-c", "c-1"])
case("notify no token", A + ["notify-users-cluster-failure"], env={"QOVERY_CLI_ACCESS_TOKEN": ""}, context={"access_token": ""})
# update
case("update missing flags", A + ["update"])
case("update dry run", A + ["update", "-c", "c-1", "-v", "1.31"], stdin="yes\n", fixtures=[fx("POST", "/cluster/update/c-1", 200, {})])
case("update", A + ["update", "-c", "c-1", "-v", "1.31", "-y"], stdin="yes\n", fixtures=[fx("POST", "/cluster/update/c-1", 200, {})])
case("update error", A + ["update", "-c", "c-1", "-v", "1.31", "-y"], stdin="yes\n")
case("update refused", A + ["update", "-c", "c-1", "-v", "1.31"], stdin="no\n")
# update-bulk
case("update-bulk missing flags", A + ["update-bulk"])
case("update-bulk too many", A + ["update-bulk", "-v", "1.31", "-k", "AWS", "-p", "21"])
case("update-bulk dry run", A + ["update-bulk", "-v", "1.31", "-k", "AWS"], stdin="yes\n", fixtures=[fx("POST", "/cluster/update", 200, ["c-1"])])
case("update-bulk", A + ["update-bulk", "-v", "1.31", "-k", "GCP", "-p", "4", "-y"], stdin="yes\n", fixtures=[fx("POST", "/cluster/update", 202, ["c-1"])])
case("update-bulk error", A + ["update-bulk", "-v", "1.31", "-k", "AWS"], stdin="yes\n")
# Go builds the body with fmt.Sprintf: a quote in a flag value yields the same invalid JSON
case("update-bulk quoted values", A + ["update-bulk", "-v", '1.31"x', "-k", 'A\\WS'], stdin="yes\n", fixtures=[fx("POST", "/cluster/update", 200, ["c-1"])])
case("update-bulk connection refused", A + ["update-bulk", "-v", "1.31", "-k", "AWS"], stdin="yes\n", env={"ADMIN_URL": "http://127.0.0.1:1"})
# k9s
KC = [fx("GET", "/organization/00000000-0000-0000-000000000000/cluster/k9s-test/kubeconfig", 200, body_raw="apiVersion: v1\n")]
case("k9s no bastion addr", A + ["k9s", "k9s-test"])
# Go's checkEnv requires BASTION_ADDR even with --no-bastion
case("k9s no-bastion no bastion addr", A + ["k9s", "-n", "k9s-test"], fixtures=KC)
case("k9s no args", A + ["k9s"], env={"BASTION_ADDR": "127.0.0.1"})
case("k9s missing binary", A + ["k9s", "-n", "k9s-test"], env={"BASTION_ADDR": "127.0.0.1", **NOPATH}, fixtures=KC)
case("k9s read-write missing binary", A + ["k9s", "-n", "-w", "k9s-test"], env={"BASTION_ADDR": "127.0.0.1", **NOPATH}, fixtures=KC)
case("k9s ssh missing", A + ["k9s", "k9s-test"], env={"BASTION_ADDR": "127.0.0.1", **NOPATH}, fixtures=KC)
case("k9s kubeconfig error", A + ["k9s", "-n", "k9s-test"], env={"BASTION_ADDR": "127.0.0.1", **NOPATH})
# load-aws-credentials
case("load-aws missing org", A + ["load-aws-credentials"])
case("load-aws", A + ["load-aws-credentials", "-r", "arn:aws:iam::1:role/x", "-o", "org-1", "-c", "c-1"], env={"SHELL": "/bin/true"},
     fixtures=[fx("POST", "/aws/credentials/assume-role", 200, {"access_key_id": "a", "secret_access_key": "s", "session_token": "t"})])
case("load-aws shell fails", A + ["load-aws-credentials", "-o", "org-1"], env={"SHELL": "/bin/false"},
     fixtures=[fx("POST", "/aws/credentials/assume-role", 200, {"access_key_id": "a"})])
case("load-aws shell missing", A + ["load-aws-credentials", "-o", "org-1"], env={"SHELL": "/nonexistent/sh"},
     fixtures=[fx("POST", "/aws/credentials/assume-role", 200, {"access_key_id": "a"})])
case("load-aws error", A + ["load-aws-credentials", "-o", "org-1"], fixtures=[fx("POST", "/aws/credentials/assume-role", 403, body_raw="denied")])
# load-credentials
LC = [fx("GET", "/organization/00000000-0000-0000-000000000000/cluster/lc-test/kubeconfig", 200, body_raw="users:\n- exec:\n    command: qovery\n")]
case("load-credentials", A + ["load-credentials", "-n", "-c", "lc-test"], env={"SHELL": "/bin/true", **NOPATH},
     fixtures=LC + [fx("GET", "/cluster/lc-test/credential", 200, {"access_key_id": "a"})])
case("load-credentials gcp", A + ["load-credentials", "-n", "-c", "lc-test"], env={"SHELL": "/bin/true", **NOPATH},
     fixtures=LC + [fx("GET", "/cluster/lc-test/credential", 200, {"gcp_project_id": "p"})])
case("load-credentials empty", A + ["load-credentials", "-n", "-c", "lc-test"], fixtures=[fx("GET", "/cluster/lc-test/credential", 200, {})])
case("load-credentials error", A + ["load-credentials", "-n", "-c", "lc-test"])
case("load-credentials no bastion addr", A + ["load-credentials", "-c", "lc-test"])
case("load-credentials ssh missing", A + ["load-credentials", "-c", "lc-test"], env={"BASTION_ADDR": "127.0.0.1", **NOPATH},
     fixtures=[fx("GET", "/cluster/lc-test/credential", 200, {})])

scenario = {
    "env": {"ADMIN_URL": "$MOCK"},
    "fixtures": [
        fx("GET", "/listClustersEligibleToUpdate", body=ELIGIBLE),
        fx("GET", "/operator/clusters", body=FLEET),
    ],
    "cases": cases,
}
json.dump(scenario, open(OUT, "w"), indent=1)
print(len(cases), "cases")
