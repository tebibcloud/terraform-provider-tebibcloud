package mockapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// Apps (ADR 0058): create from an image or a GitHub repository, processes, environment,
// database attachment, domains and deployments. Like the rest of the fake it checks only the
// rules the provider relies on. Environment values are kept apart from the object: the real API
// returns variable names only.

const appDomain = "app.example"

var appProcessKinds = []string{"web", "worker", "cron"}

// AppEnv returns the environment values of an app (for tests).
func (s *Server) AppEnv(id string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.appEnv[id] {
		out[k] = v
	}
	return out
}

// ResetCalls forgets the calls so far, to check what a later step sends.
func (s *Server) ResetCalls() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

func asStrings(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

// appProcess merges the request into a process (defaults for a new one).
func appProcess(kind string, prior, body map[string]any) (map[string]any, *apiErr) {
	p := prior
	if p == nil {
		p = map[string]any{
			"type": kind, "command": []any{}, "size": "xs", "replicas": 1, "autoscale": false,
			"min_replicas": 1, "max_replicas": 1, "autoscale_metric": "cpu", "autoscale_target": 70,
			"port": nil, "health_path": nil, "schedule": nil, "concurrency_policy": nil, "timeout_seconds": nil,
		}
		switch kind {
		case "web":
			p["port"], p["health_path"] = 8080, "/"
		case "cron":
			p["concurrency_policy"], p["timeout_seconds"] = "forbid", 3600
		}
	}
	for _, k := range []string{"size", "replicas", "autoscale", "min_replicas", "max_replicas",
		"autoscale_metric", "autoscale_target", "command"} {
		if v, ok := body[k]; ok && v != nil {
			p[k] = v
		}
	}
	for _, k := range []string{"port", "health_path"} {
		if v, ok := body[k]; ok && v != nil {
			if kind != "web" {
				return nil, fail(422, "InvalidRequest", k+": only for the web process")
			}
			p[k] = v
		}
	}
	for _, k := range []string{"schedule", "concurrency_policy", "timeout_seconds"} {
		if v, ok := body[k]; ok && v != nil {
			if kind != "cron" {
				return nil, fail(422, "InvalidRequest", k+": only for the cron process")
			}
			p[k] = v
		}
	}
	if kind == "cron" && str(p["schedule"]) == "" {
		return nil, fail(422, "InvalidRequest", "schedule: a cron process needs a schedule")
	}
	if toFloat(p["min_replicas"]) > toFloat(p["max_replicas"]) {
		return nil, fail(422, "InvalidRequest", "min_replicas: more than max_replicas")
	}
	return p, nil
}

func (s *Server) setAppProcess(o map[string]any, kind string, p map[string]any) {
	var out []any
	replaced := false
	for _, x := range o["processes"].([]any) {
		if m := x.(map[string]any); m["type"] == kind {
			out, replaced = append(out, p), true
		} else {
			out = append(out, x)
		}
	}
	if !replaced {
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return processRank(out[i].(map[string]any)["type"]) < processRank(out[j].(map[string]any)["type"])
	})
	o["processes"] = out
}

func processRank(v any) int {
	for i, k := range appProcessKinds {
		if k == v {
			return i
		}
	}
	return len(appProcessKinds)
}

func (s *Server) newRelease(o map[string]any) {
	n := 1
	if r, ok := o["release"].(map[string]any); ok {
		n = int(toFloat(r["number"])) + 1
	}
	o["release"] = map[string]any{"id": fmt.Sprintf("rel-%s-%d", str(o["id"]), n), "number": n, "image": o["image"]}
	o["serving_release"] = n
}

func (s *Server) syncEnvKeys(o map[string]any) {
	keys := []any{}
	var names []string
	for k := range s.appEnv[str(o["id"])] {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		keys = append(keys, k)
	}
	o["env_keys"] = keys
}

// initApp fills a new app from the create request.
func (s *Server) initApp(id string, o, body map[string]any) *apiErr {
	image, gh := str(body["image"]), body["github"]
	if (image == "") == (gh == nil) {
		return fail(422, "InvalidRequest", "give exactly one of image or github")
	}
	o["source"], o["image"], o["github_repo"], o["github_branch"], o["root_dir"] = "image", image, "", "", ""
	o["auto_deploy"] = false
	if m, ok := gh.(map[string]any); ok {
		o["source"], o["image"] = "github", ""
		o["github_repo"], o["github_branch"] = str(m["repo"]), orDefault(m["branch"], "main")
		o["root_dir"], o["auto_deploy"] = str(m["root_dir"]), m["auto_deploy"] != false
	}
	if v := body["registry_credential_id"]; v != nil && image == "" {
		return fail(422, "InvalidRequest", "registry_credential_id: only for an image")
	}
	o["registry_credential_id"] = body["registry_credential_id"]
	o["hostname"] = str(o["name"]) + "." + appDomain
	o["url"] = "https://" + str(o["hostname"])
	o["database_id"], o["zone"] = nil, nil
	o["vpc_id"], o["subnet_id"] = orDefault(body["vpc_id"], "vpc-1"), orDefault(body["subnet_id"], "subnet-1")
	o["domains"] = []any{map[string]any{
		"id": "dom-" + id, "hostname": o["hostname"], "kind": "default", "status": "active",
		"status_reason": "", "verified": true, "cname_target": nil, "certificate_id": nil,
	}}
	o["processes"] = []any{}
	web, _ := body["web"].(map[string]any)
	for _, kind := range appProcessKinds {
		in, given := body[kind].(map[string]any)
		if !given && kind != "web" {
			continue
		}
		if kind == "web" && !given {
			in = web
		}
		p, e := appProcess(kind, nil, in)
		if e != nil {
			return e
		}
		s.setAppProcess(o, kind, p)
	}
	if s.appEnv == nil {
		s.appEnv = map[string]map[string]string{}
	}
	s.appEnv[id] = map[string]string{}
	if env, ok := body["env"].(map[string]any); ok {
		for k, v := range env {
			s.appEnv[id][k] = str(v)
		}
	}
	s.syncEnvKeys(o)
	s.newRelease(o)
	return nil
}

func (s *Server) patchApp(o, body map[string]any) *apiErr {
	if gh, ok := body["github"].(map[string]any); ok {
		if o["source"] != "github" {
			return fail(422, "InvalidRequest", "github: the app is not built from a repository")
		}
		for src, dst := range map[string]string{"branch": "github_branch", "root_dir": "root_dir", "auto_deploy": "auto_deploy"} {
			if v, ok := gh[src]; ok && v != nil {
				o[dst] = v
			}
		}
	}
	return nil
}

func (s *Server) touchApp(ip string, o map[string]any) {
	s.newRelease(o)
	o["state"] = "updating"
	s.settleLater(ip, false, nil)
}

// appPart handles /apps/{id}/<what>.
func (s *Server) appPart(method, pp, ip string, o map[string]any, rest []string, body map[string]any) (int, any, *apiErr) {
	id := str(o["id"])
	if o["state"] == "deleting" {
		return 0, nil, conflict("It is being deleted")
	}
	switch {
	case rest[0] == "env" && method == http.MethodPatch:
		env := s.appEnv[id]
		set, _ := body["set"].(map[string]any)
		for k, v := range set {
			env[k] = str(v)
		}
		for _, k := range asStrings(body["unset"]) {
			delete(env, str(k))
		}
		s.syncEnvKeys(o)
		s.touchApp(ip, o)
		return 202, map[string]any{"env_version": o["serving_release"], "keys": o["env_keys"]}, nil
	case rest[0] == "env" && method == http.MethodGet:
		return 200, map[string]any{"env_version": o["serving_release"], "keys": o["env_keys"]}, nil
	case rest[0] == "processes" && len(rest) == 2:
		return s.appProcessCall(method, ip, o, rest[1], body)
	case rest[0] == "deployments" && method == http.MethodPost:
		if v := str(body["image"]); v != "" {
			if o["source"] != "image" {
				return 0, nil, fail(422, "InvalidRequest", "image: the app is built from a repository")
			}
			o["image"] = v
		}
		if v, ok := body["registry_credential_id"]; ok {
			o["registry_credential_id"] = v
		}
		s.touchApp(ip, o)
		return 202, o, nil
	case rest[0] == "database" && method == http.MethodPut:
		dbID, password := str(body["database_id"]), str(body["password"])
		if password == "" {
			return 0, nil, fail(422, "InvalidRequest", "password: field required")
		}
		if _, ok := s.objs[pp+"/databases/"+dbID]; !ok {
			return 0, nil, fail(400, "InvalidRequest", "database_id: database not found")
		}
		if o["database_id"] != nil {
			return 0, nil, conflict("The app already has a database")
		}
		o["database_id"] = dbID
		s.appEnv[id]["DATABASE_URL"] = "postgres://app:" + password + "@" + dbID
		s.syncEnvKeys(o)
		s.touchApp(ip, o)
		return 202, o, nil
	case rest[0] == "database" && method == http.MethodDelete:
		if o["database_id"] == nil {
			return 0, nil, notFound("Database attachment")
		}
		o["database_id"] = nil
		delete(s.appEnv[id], "DATABASE_URL")
		s.syncEnvKeys(o)
		s.touchApp(ip, o)
		return 202, o, nil
	case rest[0] == "domains":
		return s.appDomains(method, o, rest[1:], body)
	}
	return 0, nil, notFound("Route")
}

func (s *Server) appProcessCall(method, ip string, o map[string]any, kind string, body map[string]any) (int, any, *apiErr) {
	known := false
	for _, k := range appProcessKinds {
		known = known || k == kind
	}
	if !known {
		return 0, nil, notFound("Process")
	}
	var current map[string]any
	for _, x := range o["processes"].([]any) {
		if m := x.(map[string]any); m["type"] == kind {
			current = m
		}
	}
	switch method {
	case http.MethodPut:
		if current != nil {
			return 0, nil, conflict("The app already has a " + kind + " process")
		}
		p, e := appProcess(kind, nil, body)
		if e != nil {
			return 0, nil, e
		}
		s.setAppProcess(o, kind, p)
	case http.MethodPatch:
		if current == nil {
			return 0, nil, notFound("Process")
		}
		p, e := appProcess(kind, current, body)
		if e != nil {
			return 0, nil, e
		}
		s.setAppProcess(o, kind, p)
	case http.MethodDelete:
		if current == nil {
			return 0, nil, notFound("Process")
		}
		if kind == "web" {
			return 0, nil, fail(400, "InvalidRequest", "The web process can't be removed")
		}
		var out []any
		for _, x := range o["processes"].([]any) {
			if x.(map[string]any)["type"] != kind {
				out = append(out, x)
			}
		}
		o["processes"] = out
	default:
		return 0, nil, fail(405, "InvalidRequest", "Method not allowed")
	}
	s.touchApp(ip, o)
	return 202, o, nil
}

func (s *Server) appDomains(method string, o map[string]any, rest []string, body map[string]any) (int, any, *apiErr) {
	domains := o["domains"].([]any)
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		return 200, domains, nil
	case len(rest) == 0 && method == http.MethodPost:
		host := strings.ToLower(str(body["hostname"]))
		if host == "" {
			return 0, nil, fail(422, "InvalidRequest", "hostname: field required")
		}
		for _, d := range domains {
			if d.(map[string]any)["hostname"] == host {
				return 0, nil, conflict("The app is already served on " + host)
			}
		}
		d := map[string]any{
			"id": s.id("dom"), "hostname": host, "kind": "custom", "status": "pending", "status_reason": "",
			"verified": false, "cname_target": o["hostname"], "certificate_id": nil,
		}
		o["domains"] = append(domains, d)
		return 202, d, nil
	case len(rest) == 1 && method == http.MethodDelete:
		var out []any
		found := false
		for _, d := range domains {
			if d.(map[string]any)["id"] == rest[0] && d.(map[string]any)["kind"] == "custom" {
				found = true
				continue
			}
			out = append(out, d)
		}
		if !found {
			return 0, nil, notFound("Domain")
		}
		o["domains"] = out
		return 204, nil, nil
	}
	return 0, nil, notFound("Route")
}
