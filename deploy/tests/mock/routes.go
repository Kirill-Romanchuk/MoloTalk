package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
)

type publicRoute struct {
	path    string
	service string
}

var serviceForRPC = map[string]string{
	"molotalk.v1.AuthService":     "auth",
	"molotalk.v1.ChatService":     "chat",
	"molotalk.v1.MediaService":    "media",
	"molotalk.v1.PresenceService": "presence",
}

func loadRoutingContracts() ([]publicRoute, []string, error) {
	public, err := readRPCPaths("/contracts/public.json", "molotalk.v1")
	if err != nil {
		return nil, nil, err
	}
	internal, err := readRPCPaths("/contracts/internal.json", "molotalk.internal.v1")
	if err != nil {
		return nil, nil, err
	}
	routes := make([]publicRoute, 0, len(public))
	for _, path := range public {
		serviceName, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		service, ok := serviceForRPC[serviceName]
		if !ok {
			return nil, nil, fmt.Errorf("public OpenAPI: no upstream for POST %s", path)
		}
		routes = append(routes, publicRoute{path: path, service: service})
	}
	data, err := os.ReadFile("/caddy-data/routing.json")
	if err != nil {
		return nil, nil, fmt.Errorf("read adapted Caddy routes: %w", err)
	}
	if err := checkCaddyRoutes(data, routes); err != nil {
		return nil, nil, err
	}
	fmt.Printf("PASS Caddy/OpenAPI route comparison: %d public RPCs\n", len(routes))
	return routes, internal, nil
}

func readRPCPaths(file, namespace string) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	paths, err := openAPIRPCPaths(data, namespace)
	if err != nil {
		return nil, fmt.Errorf("OpenAPI %s: %w", file, err)
	}
	return paths, nil
}

func openAPIRPCPaths(data []byte, namespace string) ([]string, error) {
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	if len(spec.Paths) == 0 {
		return nil, errors.New("RPC catalog is empty")
	}
	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		service, method, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if !ok || !strings.HasPrefix(path, "/"+namespace+".") || len(service) <= len(namespace)+1 ||
			method == "" || strings.ContainsAny(path, "*{}") || strings.Contains(method, "/") {
			return nil, fmt.Errorf("unexpected RPC path %s", path)
		}
		operations := spec.Paths[path]
		for _, otherMethod := range []string{"delete", "get", "head", "options", "patch", "put", "trace"} {
			if _, ok := operations[otherMethod]; ok {
				return nil, fmt.Errorf("unexpected operation %s %s", strings.ToUpper(otherMethod), path)
			}
		}
		if len(operations["post"]) == 0 || string(operations["post"]) == "null" {
			return nil, fmt.Errorf("missing operation POST %s", path)
		}
	}
	return paths, nil
}

type matcherSet map[string]json.RawMessage

type adaptedRoute struct {
	Match  []matcherSet     `json:"match"`
	Handle []adaptedHandler `json:"handle"`
}

type adaptedHandler struct {
	Handler   string         `json:"handler"`
	Routes    []adaptedRoute `json:"routes"`
	Upstreams []struct {
		Dial string `json:"dial"`
	} `json:"upstreams"`
}

type proxyTarget struct {
	dial   string
	method string
}

func checkCaddyRoutes(data []byte, public []publicRoute) error {
	var config struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Routes []adaptedRoute `json:"routes"`
					Listen []string       `json:"listen"`
				} `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("adapted Caddy config: %w", err)
	}
	expected := map[string]proxyTarget{"/ws": {dial: "gateway:" + servicePorts["gateway"]}}
	for _, route := range public {
		expected[route.path] = proxyTarget{dial: route.service + ":" + servicePorts[route.service], method: http.MethodPost}
	}
	seen := make(map[string]bool, len(expected))
	for _, server := range config.Apps.HTTP.Servers {
		if slices.Equal(server.Listen, []string{":444"}) {
			objectRoutes := map[string]proxyTarget{
				"/molotalk/avatars/temp/*":      {dial: "minio:9000", method: http.MethodPut},
				"/molotalk/avatars/versions/*":  {dial: "minio:9000", method: http.MethodGet},
				"/molotalk/messages/temp/*":     {dial: "minio:9000", method: http.MethodPut},
				"/molotalk/messages/versions/*": {dial: "minio:9000", method: http.MethodGet},
			}
			objectSeen := make(map[string]bool, len(objectRoutes))
			if err := visitProxyRoutes(server.Routes, nil, objectRoutes, objectSeen); err != nil {
				return err
			}
			if len(objectSeen) != len(objectRoutes) {
				return errors.New("S3 listener is missing an object route")
			}
			continue
		}
		if err := visitProxyRoutes(server.Routes, nil, expected, seen); err != nil {
			return err
		}
	}
	for _, route := range public {
		if !seen[route.path] {
			return fmt.Errorf("Caddy is missing POST %s", route.path)
		}
	}
	if !seen["/ws"] {
		return errors.New("Caddy is missing the /ws route")
	}
	return nil
}

func visitProxyRoutes(routes []adaptedRoute, ancestors [][]matcherSet, expected map[string]proxyTarget, seen map[string]bool) error {
	for _, route := range routes {
		chain := ancestors
		if len(route.Match) > 0 {
			chain = append(chain, route.Match)
		}
		for _, handler := range route.Handle {
			if handler.Handler == "reverse_proxy" {
				if err := checkProxyRule(chain, handler, expected, seen); err != nil {
					return err
				}
			}
			if err := visitProxyRoutes(handler.Routes, chain, expected, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkProxyRule(chain [][]matcherSet, handler adaptedHandler, expected map[string]proxyTarget, seen map[string]bool) error {
	if len(handler.Upstreams) != 1 {
		return errors.New("Caddy reverse_proxy must have exactly one upstream")
	}
	dial := handler.Upstreams[0].Dial
	matchers := make(map[string][]string)
	for _, level := range chain {
		if len(level) != 1 {
			return fmt.Errorf("Caddy proxy to %s has alternative matcher sets", dial)
		}
		for key, payload := range level[0] {
			switch key {
			case "host", "method", "path":
			default:
				return fmt.Errorf("Caddy proxy to %s uses unsupported matcher %s", dial, key)
			}
			if _, exists := matchers[key]; exists {
				return fmt.Errorf("Caddy proxy to %s repeats the %s matcher", dial, key)
			}
			var values []string
			if err := json.Unmarshal(payload, &values); err != nil || len(values) == 0 {
				return fmt.Errorf("Caddy proxy to %s has invalid %s matcher", dial, key)
			}
			matchers[key] = values
		}
	}
	paths := matchers["path"]
	if len(paths) == 0 || !slices.Equal(matchers["host"], []string{"localhost"}) {
		return fmt.Errorf("Caddy proxy to %s must have explicit paths on localhost", dial)
	}
	for _, path := range paths {
		target, ok := expected[path]
		if !ok && strings.Contains(path, "*") {
			return fmt.Errorf("Caddy proxy to %s uses wildcard path %s", dial, path)
		}
		if !ok {
			return fmt.Errorf("unexpected Caddy proxy path %s to %s", path, dial)
		}
		if path == "/ws" {
			if len(paths) != 1 || len(matchers["method"]) != 0 {
				return errors.New("Caddy /ws must use its own exact path matcher")
			}
		} else if !slices.Equal(matchers["method"], []string{target.method}) {
			return fmt.Errorf("Caddy %s uses methods %v, want %s only", path, matchers["method"], target.method)
		}
		if seen[path] {
			return fmt.Errorf("duplicate Caddy proxy path %s", path)
		}
		if target.dial != dial {
			return fmt.Errorf("Caddy %s reaches upstream %s, want %s", path, dial, target.dial)
		}
		seen[path] = true
	}
	return nil
}
