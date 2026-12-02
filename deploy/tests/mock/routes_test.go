package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestOpenAPIRPCPaths(t *testing.T) {
	const login = "/molotalk.v1.AuthService/Login"
	const logout = "/molotalk.v1.AuthService/Logout"
	for _, tc := range []struct {
		name  string
		paths string
		want  []string
		err   string
	}{
		{name: "post and metadata", paths: fmt.Sprintf(`{%q: {"post": {}}, %q: {"parameters": [], "post": {}}}`, logout, login), want: []string{login, logout}},
		{name: "empty", paths: `{}`, err: "catalog is empty"},
		{name: "missing post", paths: fmt.Sprintf(`{%q: {"parameters": []}}`, login), err: "missing operation POST " + login},
		{name: "wrong method", paths: fmt.Sprintf(`{%q: {"post": {}, "get": {}}}`, login), err: "unexpected operation GET " + login},
		{name: "unexpected namespace", paths: `{"/molotalk.internal.v1.AuthInternalService/IntrospectSession": {"post": {}}}`, err: "unexpected RPC path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := openAPIRPCPaths([]byte(`{"paths":`+tc.paths+`}`), "molotalk.v1")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("paths = %v, error = %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestCheckCaddyRoutes(t *testing.T) {
	const login = "/molotalk.v1.AuthService/Login"
	const logout = "/molotalk.v1.AuthService/Logout"
	const authAddress = "auth:8081"
	gateway := proxyRule("", "gateway:8085", "/ws")
	valid := proxyRule("POST", authAddress, login, logout)
	public := []publicRoute{{path: login, service: "auth"}, {path: logout, service: "auth"}}

	for _, tc := range []struct {
		name  string
		rules []string
		err   string
	}{
		{name: "inherit host and POST through subroutes", rules: []string{valid, gateway}},
		{name: "missing route", rules: []string{proxyRule("POST", authAddress, login), gateway}, err: "Caddy is missing POST " + logout},
		{name: "unexpected route", rules: []string{proxyRule("POST", authAddress, login, logout, login+"Extra"), gateway}, err: "unexpected Caddy proxy path " + login + "Extra"},
		{name: "duplicate route", rules: []string{valid, proxyRule("POST", authAddress, login), gateway}, err: "duplicate Caddy proxy path " + login},
		{name: "wrong method", rules: []string{proxyRule("GET", authAddress, login, logout), gateway}, err: login + " uses methods [GET], want POST only"},
		{name: "missing method", rules: []string{proxyRule("", authAddress, login, logout), gateway}, err: login + " uses methods [], want POST only"},
		{name: "wrong upstream", rules: []string{proxyRule("POST", "chat:8082", login, logout), gateway}, err: login + " reaches upstream chat:8082, want " + authAddress},
		{name: "wildcard", rules: []string{proxyRule("POST", authAddress, login+"*", logout), gateway}, err: "uses wildcard path " + login + "*"},
		{name: "missing websocket route", rules: []string{valid}, err: "Caddy is missing the /ws route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := fmt.Sprintf(`{"apps":{"http":{"servers":{"srv0":{"routes":[{
				"match":[{"host":["localhost"]}],
				"handle":[{"handler":"subroute","routes":[%s]}]
			}]}}}}}`, strings.Join(tc.rules, ","))
			err := checkCaddyRoutes([]byte(config), public)
			if tc.err == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("error = %v, want %q", err, tc.err)
			}
		})
	}
}

func proxyRule(method, dial string, paths ...string) string {
	pathJSON, _ := json.Marshal(paths)
	methodJSON := ""
	if method != "" {
		methodJSON = fmt.Sprintf(`"method":[%q],`, method)
	}
	return fmt.Sprintf(`{
		"match":[{%s"path":%s}],
		"handle":[{"handler":"subroute","routes":[{"handle":[
			{"handler":"reverse_proxy","upstreams":[{"dial":%q}]}
		]}]}]
	}`, methodJSON, pathJSON, dial)
}

func TestAvatarProxyAcceptsOnlyScopedRoutesOnItsListener(t *testing.T) {
	const upload = "/molotalk/avatars/temp/*"
	const download = "/molotalk/avatars/versions/*"
	for _, tt := range []struct {
		name, listen, first string
		want                string
	}{
		{"isolated", ":444", proxyRule("PUT", "minio:9000", upload), ""},
		{"app listener", ":443", proxyRule("PUT", "minio:9000", upload), "uses wildcard path"},
		{"broad upload", ":444", proxyRule("PUT", "minio:9000", "/molotalk/*"), "uses wildcard path"},
		{"wrong method", ":444", proxyRule("GET", "minio:9000", upload), "want PUT only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config := fmt.Sprintf(`{"apps":{"http":{"servers":{
				"app":{"listen":[":443"],"routes":[{"match":[{"host":["localhost"]}],
					"handle":[{"handler":"subroute","routes":[%s]}]}]},
				"s3":{"listen":[%q],"routes":[{"match":[{"host":["localhost"]}],
					"handle":[{"handler":"subroute","routes":[%s,%s]}]}]}
			}}}}`, proxyRule("", "gateway:8085", "/ws"), tt.listen, tt.first,
				proxyRule("GET", "minio:9000", download)+","+
					proxyRule("PUT", "minio:9000", "/molotalk/messages/temp/*")+","+
					proxyRule("GET", "minio:9000", "/molotalk/messages/versions/*"))
			err := checkCaddyRoutes([]byte(config), nil)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("checkCaddyRoutes error = %v, want %q", err, tt.want)
			}
		})
	}
}
