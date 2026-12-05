package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

var dockerSocket = "/var/run/docker.sock"

type dockerContainer struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	ImageID string            `json:"ImageID"`
	Labels  map[string]string `json:"Labels"`
}

type dockerInspect struct {
	ID              string          `json:"Id"`
	Name            string          `json:"Name"`
	Config          json.RawMessage `json:"Config"`
	HostConfig      json.RawMessage `json:"HostConfig"`
	NetworkSettings json.RawMessage `json:"NetworkSettings"`
}

// The Docker clients must be created once and shared. Every http.Transport
// owns a keep-alive pool; a Transport built per request is never closed, so
// each one kept its idle unix-socket connection open forever, leaking one fd
// here and one in dockerd per API call until dockerd ran out of descriptors.
var (
	dockerHTTP = &http.Client{
		Timeout:   60 * time.Second,
		Transport: newDockerTransport(0),
	}
	// No overall timeout: pulls stream for as long as the download takes.
	dockerPullHTTP = &http.Client{
		Transport: newDockerTransport(30 * time.Second),
	}
)

func newDockerTransport(responseHeaderTimeout time.Duration) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := &net.Dialer{Timeout: 30 * time.Second}
			return dialer.DialContext(ctx, "unix", dockerSocket)
		},
		MaxIdleConnsPerHost:   5,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
}

func dockerAPI(method, path string, body io.Reader) (*http.Response, error) {
	client := dockerHTTP
	url := "http://localhost" + path
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return client.Do(req)
}

func listContainers() ([]dockerContainer, error) {
	resp, err := dockerAPI("GET", "/containers/json?all=false&digests=1", nil)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	defer resp.Body.Close()
	var containers []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return containers, nil
}

func inspectContainer(id string) (*dockerInspect, error) {
	resp, err := dockerAPI("GET", "/containers/"+id+"/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var inspect dockerInspect
	if err := json.NewDecoder(resp.Body).Decode(&inspect); err != nil {
		return nil, err
	}
	return &inspect, nil
}

type PullProgress struct {
	Layer   string `json:"layer"`
	Current int64  `json:"current"`
	Total   int64  `json:"total"`
	Percent int    `json:"percent"`
	Status  string `json:"status"`
}

func IsRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "429") ||
		strings.Contains(msg, "toomanyrequests") ||
		strings.Contains(msg, "pull rate limit") ||
		strings.Contains(msg, "too many requests")
}

func registryAliases(hostname string) []string {
	switch hostname {
	case "registry-1.docker.io", "docker.io", "index.docker.io", "https://index.docker.io/v1/":
		return []string{"https://index.docker.io/v1/", "registry-1.docker.io", "docker.io", "index.docker.io"}
	default:
		return []string{hostname}
	}
}

func buildRegistryAuthHeader(serverAddress, auth string) (string, error) {
	username, password, ok := strings.Cut(auth, ":")
	if !ok || username == "" || password == "" {
		return "", fmt.Errorf("invalid registry auth, expected username:password")
	}
	payload, err := json.Marshal(struct {
		Username      string `json:"username"`
		Password      string `json:"password"`
		ServerAddress string `json:"serveraddress,omitempty"`
	}{
		Username:      username,
		Password:      password,
		ServerAddress: serverAddress,
	})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(payload), nil
}

func validateRegistryAuth() {
	auth := strings.TrimSpace(os.Getenv("DOCKER_REGISTRY_AUTH"))
	if auth == "" {
		return
	}
	if strings.HasPrefix(auth, "{") {
		var authByRegistry map[string]string
		if err := json.Unmarshal([]byte(auth), &authByRegistry); err != nil {
			log.Printf("warning: DOCKER_REGISTRY_AUTH JSON parse failed: %v", err)
			return
		}
		registries := make([]string, 0, len(authByRegistry))
		for registry, creds := range authByRegistry {
			if registry != strings.TrimSpace(registry) {
				log.Printf("warning: DOCKER_REGISTRY_AUTH registry key %q has leading or trailing whitespace", registry)
				return
			}
			if creds != strings.TrimSpace(creds) {
				log.Printf("warning: DOCKER_REGISTRY_AUTH entry for %s has leading or trailing whitespace", registry)
				return
			}
			username, password, ok := strings.Cut(creds, ":")
			if !ok || username == "" || password == "" {
				log.Printf("warning: DOCKER_REGISTRY_AUTH entry for %s is not username:password", registry)
				return
			}
			registries = append(registries, registry)
		}
		sort.Strings(registries)
		log.Printf("DOCKER_REGISTRY_AUTH configured for registries: %s", strings.Join(registries, ", "))
		return
	}
	username, password, ok := strings.Cut(auth, ":")
	if !ok || username == "" || password == "" {
		log.Printf("warning: DOCKER_REGISTRY_AUTH should be username:password or JSON map")
		return
	}
	log.Printf("DOCKER_REGISTRY_AUTH configured for Docker Hub shorthand auth")
}

func pullImageStream(image string, progressFn func(PullProgress)) error {
	v := url.Values{}
	v.Set("fromImage", image)
	client := dockerPullHTTP
	req, err := http.NewRequest("POST", "http://localhost/images/create?"+v.Encode(), nil)
	if err != nil {
		return fmt.Errorf("pull request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	auth := strings.TrimSpace(os.Getenv("DOCKER_REGISTRY_AUTH"))
	if auth != "" {
		registry := ""
		if host, _, _, ok := parseImage(image); ok {
			registry = host
		}
		aliases := registryAliases(registry)
		header := ""
		var authByRegistry map[string]string
		if strings.HasPrefix(auth, "{") {
			if err := json.Unmarshal([]byte(auth), &authByRegistry); err != nil {
				return fmt.Errorf("registry auth: invalid JSON auth map: %w", err)
			}
			for _, alias := range aliases {
				if creds, ok := authByRegistry[alias]; ok && strings.TrimSpace(creds) != "" {
					header, err = buildRegistryAuthHeader(alias, creds)
					if err != nil {
						return fmt.Errorf("registry auth: %w", err)
					}
					break
				}
			}
		} else {
			for _, alias := range aliases {
				if alias == "https://index.docker.io/v1/" {
					header, err = buildRegistryAuthHeader(alias, auth)
					if err != nil {
						return fmt.Errorf("registry auth: %w", err)
					}
					break
				}
			}
		}
		if header != "" {
			req.Header.Set("X-Registry-Auth", header)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("pull request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("read error body: %w", err)
		}
		return fmt.Errorf("pull failed: %s %s", resp.Status, strings.TrimSpace(string(body)))
	}

	dec := json.NewDecoder(resp.Body)
	type layerProg struct {
		current, total int64
	}
	layers := make(map[string]*layerProg)
	for {
		var evt struct {
			Status         string `json:"status"`
			ID             string `json:"id"`
			ProgressDetail *struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
			Error string `json:"error"`
		}
		if err := dec.Decode(&evt); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("pull stream decode: %w", err)
		}
		if evt.Error != "" {
			return fmt.Errorf("pull error: %s", evt.Error)
		}
		if evt.ID == "" || evt.ProgressDetail == nil {
			progressFn(PullProgress{Status: evt.Status})
			continue
		}
		cur, tot := evt.ProgressDetail.Current, evt.ProgressDetail.Total
		if tot > 0 {
			layers[evt.ID] = &layerProg{current: cur, total: tot}
		} else if lp, ok := layers[evt.ID]; ok {
			lp.current = cur
		}
		var sumCur, sumTot int64
		for _, lp := range layers {
			sumCur += lp.current
			sumTot += lp.total
		}
		pct := 0
		if sumTot > 0 {
			pct = int(sumCur * 100 / sumTot)
		}
		progressFn(PullProgress{
			Layer:   evt.ID,
			Current: sumCur,
			Total:   sumTot,
			Percent: pct,
			Status:  evt.Status,
		})
	}
}

func getLocalDigest(image string) (string, error) {
	resp, err := dockerAPI("GET", "/images/"+image+"/json", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var data struct {
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", err
	}
	for _, d := range data.RepoDigests {
		_, after, ok := strings.Cut(d, "@")
		if ok {
			return after, nil
		}
	}
	return "", fmt.Errorf("no valid digest found")
}

func getImageDigest(imageID string) (string, error) {
	resp, err := dockerAPI("GET", "/images/"+imageID+"/json", nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var data struct {
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", err
	}
	for _, d := range data.RepoDigests {
		_, after, ok := strings.Cut(d, "@")
		if ok {
			return after, nil
		}
	}
	return "", fmt.Errorf("no digest found")
}

func localDigestMatches(imageID, remoteDigest string) (bool, error) {
	if imageID == "" {
		return false, nil
	}
	resp, err := dockerAPI("GET", "/images/"+imageID+"/json", nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	var data struct {
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return false, err
	}
	foundDigest := false
	for _, d := range data.RepoDigests {
		_, after, ok := strings.Cut(d, "@")
		if !ok {
			continue
		}
		foundDigest = true
		if after == remoteDigest {
			return true, nil
		}
	}
	if !foundDigest {
		return false, fmt.Errorf("no digest found")
	}
	return false, nil
}

func resolveImageName(imageID string) string {
	resp, err := dockerAPI("GET", "/images/"+imageID+"/json", nil)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var data struct {
		RepoTags []string `json:"RepoTags"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return ""
	}
	for _, tag := range data.RepoTags {
		if tag != "<none>:<none>" {
			return tag
		}
	}
	return ""
}

func recreateContainer(id, image string) error {
	inspect, err := inspectContainer(id)
	if err != nil {
		return fmt.Errorf("inspect: %w", err)
	}

	createBody := make(map[string]interface{})
	if err := json.Unmarshal(inspect.Config, &createBody); err != nil {
		return fmt.Errorf("unmarshal container config: %w", err)
	}
	createBody["Image"] = image
	delete(createBody, "Hostname")

	var hostConfig map[string]interface{}
	if err := json.Unmarshal(inspect.HostConfig, &hostConfig); err != nil {
		return fmt.Errorf("unmarshal host config: %w", err)
	}
	createBody["HostConfig"] = hostConfig

	if inspect.NetworkSettings != nil {
		var netSettings struct {
			Networks map[string]map[string]interface{} `json:"Networks"`
		}
		if err := json.Unmarshal(inspect.NetworkSettings, &netSettings); err == nil && len(netSettings.Networks) > 0 {
			endpoints := make(map[string]interface{}, len(netSettings.Networks))
			for netName, netData := range netSettings.Networks {
				ep := map[string]interface{}{}
				for _, k := range []string{"IPAMConfig", "Aliases", "Links", "DriverOpts"} {
					if v, ok := netData[k]; ok {
						ep[k] = v
					}
				}
				endpoints[netName] = ep
			}
			createBody["NetworkingConfig"] = map[string]interface{}{
				"EndpointsConfig": endpoints,
			}
		}
	}

	body, err := json.Marshal(createBody)
	if err != nil {
		return fmt.Errorf("marshal create body: %w", err)
	}

	// The old container is kept (renamed) until the new one has started, so a
	// failed create or start can be rolled back instead of losing the container.
	// Rename happens before stop: Docker allows renaming a running container, and
	// containers started with --rm would already be gone after stop.
	name := strings.TrimPrefix(inspect.Name, "/")
	backupName := name + "-image-watch-old"

	if _, err := dockerCall("POST", "/containers/"+id+"/rename?name="+url.QueryEscape(backupName), nil); err != nil {
		return fmt.Errorf("rename old container %s: %w", id, err)
	}
	if _, err := dockerCall("POST", "/containers/"+id+"/stop?t=10", nil); err != nil {
		return errors.Join(fmt.Errorf("stop container %s: %w", id, err), renameContainer(id, name))
	}
	restore := func(cause error) error {
		if err := renameContainer(id, name); err != nil {
			return errors.Join(cause, err)
		}
		if _, err := dockerCall("POST", "/containers/"+id+"/start", nil); err != nil {
			return errors.Join(cause, fmt.Errorf("rollback: start old container %s: %w", id, err))
		}
		return cause
	}

	respBody, err := dockerCall("POST", "/containers/create?name="+url.QueryEscape(name), bytes.NewReader(body))
	if err != nil {
		return restore(fmt.Errorf("create: %w", err))
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(respBody, &created); err != nil || created.ID == "" {
		return restore(fmt.Errorf("decode create response: %v", err))
	}
	if _, err := dockerCall("POST", "/containers/"+created.ID+"/start", nil); err != nil {
		startErr := fmt.Errorf("start container %s: %w", created.ID, err)
		if _, rmErr := dockerCall("DELETE", "/containers/"+created.ID+"?force=true", nil); rmErr != nil {
			return errors.Join(startErr, fmt.Errorf("remove new container %s: %w", created.ID, rmErr))
		}
		return restore(startErr)
	}

	if _, err := dockerCall("DELETE", "/containers/"+id+"?force=true", nil); err != nil {
		log.Printf("recreate %s: new container started, but removing old container %s failed: %v", name, backupName, err)
	}
	return nil
}

// renameContainer gives the original container its name back during rollback.
func renameContainer(id, name string) error {
	if _, err := dockerCall("POST", "/containers/"+id+"/rename?name="+url.QueryEscape(name), nil); err != nil {
		return fmt.Errorf("rollback: rename %s back to %s: %w", id, name, err)
	}
	return nil
}

// dockerCall performs a Docker API request, reads the whole response, and
// turns HTTP error statuses into errors that include the daemon's message.
// 304 (e.g. "container already stopped") is not an error.
func dockerCall(method, path string, body io.Reader) ([]byte, error) {
	resp, err := dockerAPI(method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("daemon returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return b, nil
}

func pruneUnusedImages() {
	resp, err := dockerAPI("POST", "/images/prune?filters="+url.QueryEscape(`{"dangling":{"true":true}}`), nil)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		log.Printf("prune images: %v", err)
	}
}

func init() {
	if s := os.Getenv("DOCKER_SOCK"); s != "" {
		dockerSocket = s
	}
	validateRegistryAuth()
}
