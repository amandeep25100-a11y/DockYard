// Package docker is a minimal typed client for the Docker Engine API.
//
// Dockyard talks to the engine over its Unix socket rather than shelling out
// for runtime operations. It intentionally implements only the endpoints the
// platform needs (create/start/stop/remove/inspect/stats/logs/images) so the
// surface we depend on is explicit and auditable.
//
// Builds are the one exception: they are executed by the docker CLI because
// BuildKit's plain progress output is the canonical, complete build log stream
// and reimplementing that protocol would add risk without product value.
package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	http    *http.Client
	base    string
	version string

	// Retry bounds a retried read. Zero means DefaultRetry.
	Retry RetryPolicy
}

// NewLazy builds a client without contacting the engine. The control plane uses
// it so the API can start and honestly report Docker as unreachable.
func NewLazy(host string) (*Client, error) {
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	tr := &http.Transport{MaxIdleConns: 16, IdleConnTimeout: 30 * time.Second}
	var base string
	switch {
	case strings.HasPrefix(host, "unix://"):
		socket := strings.TrimPrefix(host, "unix://")
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "unix", socket)
		}
		base = "http://docker"
	case strings.HasPrefix(host, "tcp://"):
		base = "http://" + strings.TrimPrefix(host, "tcp://")
		tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	default:
		return nil, fmt.Errorf("docker: unsupported DOCKER_HOST %q", host)
	}
	return &Client{http: &http.Client{Transport: tr}, base: base}, nil
}

// Negotiate detects the engine API version. Safe to call repeatedly.
func (c *Client) Negotiate(ctx context.Context) error {
	var v struct {
		APIVersion string `json:"ApiVersion"`
		Version    string `json:"Version"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		return err
	}
	c.version = v.APIVersion
	return nil
}

func New(host string) (*Client, error) {
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	tr := &http.Transport{
		MaxIdleConns:       16,
		IdleConnTimeout:    30 * time.Second,
		DisableCompression: true,
	}
	var base string
	switch {
	case strings.HasPrefix(host, "unix://"):
		socket := strings.TrimPrefix(host, "unix://")
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			return d.DialContext(ctx, "unix", socket)
		}
		base = "http://docker"
	case strings.HasPrefix(host, "tcp://"):
		base = "http://" + strings.TrimPrefix(host, "tcp://")
		tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	default:
		return nil, fmt.Errorf("docker: unsupported DOCKER_HOST %q", host)
	}
	c := &Client{http: &http.Client{Transport: tr}, base: base}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var v struct {
		APIVersion string `json:"ApiVersion"`
		Version    string `json:"Version"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		return nil, fmt.Errorf("docker: engine unreachable: %w", err)
	}
	c.version = v.APIVersion
	return c, nil
}

func (c *Client) Version() string { return c.version }

func (c *Client) path(p string) string {
	if c.version == "" {
		return p
	}
	return "/v" + c.version + p
}

// do performs one API call. A GET is retried while the engine is unavailable;
// every other method is attempted once, because the caller may have to find out
// whether a non-idempotent change happened before trying again.
func (c *Client) do(ctx context.Context, method, p string, body any, out any) error {
	var raw []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		raw = buf
	}
	policy := c.retryPolicy()
	if method != http.MethodGet {
		policy.Attempts = 1
	}
	if policy.Attempts < 1 {
		policy.Attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < policy.Attempts; attempt++ {
		if attempt > 0 {
			if !wait(ctx, backoff(policy, attempt)) {
				return lastErr
			}
		}
		var rdr io.Reader
		if raw != nil {
			rdr = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+c.path(p), rdr)
		if err != nil {
			return err
		}
		if raw != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			if attempt+1 < policy.Attempts && IsUnavailable(err) {
				continue
			}
			return err
		}
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			apiErr := &APIError{Status: resp.StatusCode, Body: strings.TrimSpace(string(msg))}
			lastErr = apiErr
			if attempt+1 < policy.Attempts && IsUnavailable(apiErr) {
				continue
			}
			return apiErr
		}
		if out == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			return nil
		}
		err = json.NewDecoder(resp.Body).Decode(out)
		resp.Body.Close()
		return err
	}
	return lastErr
}

type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("docker API %d: %s", e.Status, e.Body)
}

func IsNotFound(err error) bool {
	var ae *APIError
	return errorsAs(err, &ae) && ae.Status == 404
}

// errorsAs is a tiny local shim to avoid importing errors in every call site.
func errorsAs(err error, target **APIError) bool {
	for err != nil {
		if ae, ok := err.(*APIError); ok {
			*target = ae
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// ---- types ----

type PortBinding struct {
	HostIP   string `json:"HostIp,omitempty"`
	HostPort string `json:"HostPort,omitempty"`
}

type HostConfig struct {
	Binds         []string                 `json:"Binds,omitempty"`
	PortBindings  map[string][]PortBinding `json:"PortBindings,omitempty"`
	Memory        int64                    `json:"Memory,omitempty"`
	NanoCPUs      int64                    `json:"NanoCpus,omitempty"`
	PidsLimit     *int64                   `json:"PidsLimit,omitempty"`
	RestartPolicy struct {
		Name              string `json:"Name"`
		MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
	} `json:"RestartPolicy"`
	SecurityOpt    []string          `json:"SecurityOpt,omitempty"`
	CapDrop        []string          `json:"CapDrop,omitempty"`
	ReadonlyRootfs bool              `json:"ReadonlyRootfs,omitempty"`
	Tmpfs          map[string]string `json:"Tmpfs,omitempty"`
	Init           *bool             `json:"Init,omitempty"`
}

// EndpointSettings attaches a container to a network with its service aliases.
// The alias is what makes `http://backend:8000` resolve inside the application
// network, so no custom service-discovery layer is needed.
type EndpointSettings struct {
	Aliases []string `json:"Aliases,omitempty"`
}

type NetworkingConfig struct {
	EndpointsConfig map[string]*EndpointSettings `json:"EndpointsConfig,omitempty"`
}

type ContainerSpec struct {
	Name             string              `json:"-"`
	Hostname         string              `json:"Hostname,omitempty"`
	Image            string              `json:"Image"`
	Env              []string            `json:"Env,omitempty"`
	Labels           map[string]string   `json:"Labels,omitempty"`
	ExposedPorts     map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig       HostConfig          `json:"HostConfig"`
	NetworkingConfig *NetworkingConfig   `json:"NetworkingConfig,omitempty"`
	StopTimeout      int                 `json:"StopTimeout,omitempty"`
}

// NetworkInfo is the part of a Docker network Dockyard verifies: which
// containers are attached and under which aliases.
type NetworkInfo struct {
	ID         string            `json:"Id"`
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Labels     map[string]string `json:"Labels"`
	Containers map[string]struct {
		Name        string `json:"Name"`
		IPv4Address string `json:"IPv4Address"`
	} `json:"Containers"`
}

// AliasesOn returns the network aliases a container is attached with, as the
// engine reports them in the container's own inspection. This is the evidence
// that internal DNS will resolve the service name.
func AliasesOn(insp *Inspection, network string) []string {
	if insp == nil {
		return nil
	}
	for name, ep := range insp.NetworkSettings.Networks {
		if name == network {
			return ep.Aliases
		}
	}
	return nil
}

type ContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Image  string            `json:"Image"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
	Labels map[string]string `json:"Labels"`
}

type HealthState struct {
	Status        string `json:"Status"`
	FailingStreak int    `json:"FailingStreak"`
	Log           []struct {
		Start    string `json:"Start"`
		End      string `json:"End"`
		ExitCode int    `json:"ExitCode"`
		Output   string `json:"Output"`
	} `json:"Log"`
}

type Inspection struct {
	ID           string `json:"Id"`
	// Image is the immutable image ID the container was created from. It is
	// compared with the image digest recorded for the deployment; Config.Image
	// is only the reference the operator asked for and may be a mutable tag.
	Image        string `json:"Image"`
	Name         string `json:"Name"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Status     string       `json:"Status"`
		Running    bool         `json:"Running"`
		Paused     bool         `json:"Paused"`
		Restarting bool         `json:"Restarting"`
		OOMKilled  bool         `json:"OOMKilled"`
		Dead       bool         `json:"Dead"`
		Pid        int          `json:"Pid"`
		ExitCode   int          `json:"ExitCode"`
		Error      string       `json:"Error"`
		StartedAt  string       `json:"StartedAt"`
		FinishedAt string       `json:"FinishedAt"`
		Health     *HealthState `json:"Health,omitempty"`
	} `json:"State"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	NetworkSettings struct {
		Ports    map[string][]PortBinding `json:"Ports"`
		Networks map[string]struct {
			Aliases   []string `json:"Aliases"`
			IPAddress string   `json:"IPAddress"`
			NetworkID string   `json:"NetworkID"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

type ImageInfo struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	Size        int64    `json:"Size"`
	Created     string   `json:"Created"`
}

type CPUUsage struct {
	TotalUsage        uint64   `json:"total_usage"`
	PercpuUsage       []uint64 `json:"percpu_usage"`
	UsageInKernelmode uint64   `json:"usage_in_kernelmode"`
	UsageInUsermode   uint64   `json:"usage_in_usermode"`
}

type CPUStats struct {
	CPUUsage       CPUUsage `json:"cpu_usage"`
	SystemCPUUsage uint64   `json:"system_cpu_usage"`
	OnlineCPUs     uint32   `json:"online_cpus"`
	ThrottlingData struct {
		Periods          uint64 `json:"periods"`
		ThrottledPeriods uint64 `json:"throttled_periods"`
		ThrottledTime    uint64 `json:"throttled_time"`
	} `json:"throttling_data"`
}

type Stats struct {
	Read        time.Time `json:"read"`
	PreRead     time.Time `json:"preread"`
	CPUStats    CPUStats  `json:"cpu_stats"`
	PreCPUStats CPUStats  `json:"precpu_stats"`
	MemoryStats struct {
		Usage   uint64            `json:"usage"`
		Limit   uint64            `json:"limit"`
		Stats   map[string]uint64 `json:"stats"`
		Failcnt uint64            `json:"failcnt"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	PidsStats struct {
		Current uint64 `json:"current"`
		Limit   uint64 `json:"limit"`
	} `json:"pids_stats"`
	BlkioStats struct {
		IoServiceBytesRecursive []struct {
			Major uint64 `json:"major"`
			Minor uint64 `json:"minor"`
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

// ---- operations ----

func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/_ping", nil, nil)
}

// ---- networks ----

// CreateNetwork creates an isolated bridge network. A pre-existing network with
// the same name is returned instead of failing, which makes deployment retries
// idempotent.
func (c *Client) CreateNetwork(ctx context.Context, name string, labels map[string]string) (string, error) {
	body := map[string]any{"Name": name, "Driver": "bridge", "CheckDuplicate": true}
	if len(labels) > 0 {
		body["Labels"] = labels
	}
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/networks/create", body, &out)
	if err != nil {
		var ae *APIError
		if errorsAs(err, &ae) && ae.Status == 409 {
			if info, ierr := c.InspectNetwork(ctx, name); ierr == nil {
				return info.ID, nil
			}
		}
		return "", err
	}
	return out.ID, nil
}

// NetworkSummary is the list form of a network: enough to compare ownership
// labels without one inspect call per network.
type NetworkSummary struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Driver string            `json:"Driver"`
	Labels map[string]string `json:"Labels"`
}

// ListNetworks lists networks matching every given label, using the same
// k=v label filter form as ListVolumes.
func (c *Client) ListNetworks(ctx context.Context, labels map[string]string) ([]NetworkSummary, error) {
	filters := map[string][]string{}
	if len(labels) > 0 {
		pairs := make([]string, 0, len(labels))
		for k, v := range labels {
			pairs = append(pairs, k+"="+v)
		}
		sort.Strings(pairs)
		filters["label"] = pairs
	}
	raw, _ := json.Marshal(filters)
	q := url.Values{"filters": {string(raw)}}
	var out []NetworkSummary
	if err := c.do(ctx, http.MethodGet, "/networks?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) InspectNetwork(ctx context.Context, name string) (*NetworkInfo, error) {
	var out NetworkInfo
	if err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ---- volumes ----

// VolumeInfo is the subset of the Docker volume object Dockyard uses.
type VolumeInfo struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Mountpoint string            `json:"Mountpoint"`
	Scope      string            `json:"Scope"`
	Labels     map[string]string `json:"Labels"`
	CreatedAt  string            `json:"CreatedAt"`
}

// CreateVolume creates a named volume with ownership labels. An existing volume
// with the same name is an error: Dockyard never adopts a volume it did not
// label, so a name collision must be resolved by a person.
func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) (*VolumeInfo, error) {
	body := map[string]any{"Name": name}
	if len(labels) > 0 {
		body["Labels"] = labels
	}
	var out VolumeInfo
	if err := c.do(ctx, http.MethodPost, "/volumes/create", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) InspectVolume(ctx context.Context, name string) (*VolumeInfo, error) {
	var out VolumeInfo
	if err := c.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoveVolume removes a named volume. A volume that is still attached to a
// container is refused by Docker unless force is set; Dockyard never forces.
func (c *Client) RemoveVolume(ctx context.Context, name string, force bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	err := c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name)+"?"+q.Encode(), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ListVolumes lists volumes matching every given label. Docker treats volume
// filters as named keys, and only "label" and "name" are accepted; labels go in
// the single "label" filter as k=v strings. Passing a label key directly is
// rejected by the engine with "invalid filter".
func (c *Client) ListVolumes(ctx context.Context, labels map[string]string) ([]VolumeInfo, error) {
	filters := map[string][]string{}
	if len(labels) > 0 {
		pairs := make([]string, 0, len(labels))
		for k, v := range labels {
			pairs = append(pairs, k+"="+v)
		}
		sort.Strings(pairs)
		filters["label"] = pairs
	}
	raw, _ := json.Marshal(filters)
	q := url.Values{"filters": {string(raw)}}
	var out struct {
		Volumes []VolumeInfo `json:"Volumes"`
	}
	if err := c.do(ctx, http.MethodGet, "/volumes?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Volumes, nil
}

// ConnectNetwork attaches an existing container to a network with aliases.
func (c *Client) ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error {
	body := map[string]any{"Container": containerID, "EndpointConfig": map[string]any{"Aliases": aliases}}
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", body, nil)
}

// DisconnectNetwork detaches a container. A container that is not attached is
// not an error: the caller is cleaning up.
func (c *Client) DisconnectNetwork(ctx context.Context, network, containerID string, force bool) error {
	body := map[string]any{"Container": containerID, "Force": force}
	err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", body, nil)
	if IsNotFound(err) {
		return nil
	}
	var ae *APIError
	if err != nil && errorsAs(err, &ae) && ae.Status == 403 {
		return nil // not attached
	}
	return err
}

func (c *Client) PullImage(ctx context.Context, ref string) error {
	// Only used for base images referenced by Dockyard itself; application
	// builds pull their own bases.
	q := url.Values{"fromImage": {ref}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+c.path("/images/create?"+q.Encode()), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 300 {
		return &APIError{Status: resp.StatusCode, Body: "image pull failed"}
	}
	return nil
}

func (c *Client) ImageInspect(ctx context.Context, ref string) (*ImageInfo, error) {
	var info ImageInfo
	if err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (c *Client) CreateContainer(ctx context.Context, spec ContainerSpec) (string, error) {
	q := url.Values{}
	if spec.Name != "" {
		q.Set("name", spec.Name)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/create?"+q.Encode(), spec, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (c *Client) StartContainer(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil)
}

func (c *Client) RestartContainer(ctx context.Context, id string, timeout time.Duration) error {
	err := c.do(ctx, http.MethodPost, "/containers/"+id+"/restart?t="+strconv.Itoa(int(timeout.Seconds())), nil, nil)
	if IsNotFound(err) {
		return err
	}
	return err
}

func (c *Client) StopContainer(ctx context.Context, id string, timeout time.Duration) error {
	secs := int(timeout.Seconds())
	if secs < 0 {
		secs = 0
	}
	err := c.do(ctx, http.MethodPost, "/containers/"+id+"/stop?t="+strconv.Itoa(secs), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	var ae *APIError
	if err != nil && errorsAs(err, &ae) && ae.Status == 304 {
		return nil // already stopped
	}
	return err
}

func (c *Client) RemoveContainer(ctx context.Context, id string, force bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	q.Set("v", "1")
	err := c.do(ctx, http.MethodDelete, "/containers/"+id+"?"+q.Encode(), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) InspectContainer(ctx context.Context, id string) (*Inspection, error) {
	var out Inspection
	if err := c.do(ctx, http.MethodGet, "/containers/"+id+"/json", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListContainers(ctx context.Context, labels map[string]string) ([]ContainerSummary, error) {
	q := url.Values{"all": {"1"}}
	if len(labels) > 0 {
		filters := map[string][]string{"label": {}}
		for k, v := range labels {
			if v == "" {
				filters["label"] = append(filters["label"], k)
			} else {
				filters["label"] = append(filters["label"], k+"="+v)
			}
		}
		buf, _ := json.Marshal(filters)
		q.Set("filters", string(buf))
	}
	var out []ContainerSummary
	if err := c.do(ctx, http.MethodGet, "/containers/json?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// StatsOnce returns a single stats sample. one-shot avoids the engine sending a
// second (pre)sample, which the CLI uses to compute deltas.
func (c *Client) StatsOnce(ctx context.Context, id string) (*Stats, error) {
	var out Stats
	if err := c.do(ctx, http.MethodGet, "/containers/"+id+"/stats?stream=false&one-shot=true", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StreamLogs follows container logs. The returned stream is demultiplexed into
// lines (stdout/stderr) and closed when the container stops or ctx is done.
func (c *Client) StreamLogs(ctx context.Context, id string, since time.Time, tail int) (io.ReadCloser, error) {
	q := url.Values{
		"follow":     {"1"},
		"stdout":     {"1"},
		"stderr":     {"1"},
		"timestamps": {"1"},
		"tail":       {strconv.Itoa(tail)},
	}
	if !since.IsZero() {
		q.Set("since", strconv.FormatInt(since.Unix(), 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+c.path("/containers/"+id+"/logs?"+q.Encode()), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &APIError{Status: resp.StatusCode, Body: string(msg)}
	}
	return resp.Body, nil
}

// LogLine is one demultiplexed container log line.
type LogLine struct {
	Stream string // "stdout" | "stderr"
	TS     time.Time
	Text   string
}

// DemuxLogs parses the Docker multiplexed log stream (8-byte frame headers) and
// calls fn for every line. TTY-less containers always use this framing.
func DemuxLogs(r io.Reader, fn func(LogLine)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	for {
		header := make([]byte, 8)
		if _, err := io.ReadFull(br, header); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		stream := "stdout"
		if header[0] == 2 {
			stream = "stderr"
		}
		size := binary.BigEndian.Uint32(header[4:8])
		if size == 0 {
			continue
		}
		if size > 4<<20 {
			return fmt.Errorf("docker: oversized log frame (%d bytes)", size)
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(br, payload); err != nil {
			return err
		}
		text := strings.TrimRight(string(payload), "\r\n")
		ts := time.Now().UTC()
		if idx := strings.IndexByte(text, ' '); idx > 0 {
			if parsed, err := time.Parse(time.RFC3339Nano, text[:idx]); err == nil {
				ts = parsed
				text = text[idx+1:]
			}
		}
		if text == "" {
			continue
		}
		fn(LogLine{Stream: stream, TS: ts, Text: text})
	}
}

// TailLogs returns up to n recent lines without following.
func (c *Client) TailLogs(ctx context.Context, id string, n int) ([]string, error) {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}, "tail": {strconv.Itoa(n)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+c.path("/containers/"+id+"/logs?"+q.Encode()), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var lines []string
	err = DemuxLogs(resp.Body, func(l LogLine) { lines = append(lines, l.Text) })
	return lines, err
}
