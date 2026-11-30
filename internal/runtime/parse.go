package runtime

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// The JSON types hold only the fields that we use. encoding/json ignores the other fields, so a new
// runtime version can add fields (DESIGN.md §9).
type jsonContainer struct {
	ID            string `json:"id"`
	Configuration struct {
		Labels map[string]string `json:"labels"`
		Image  struct {
			Reference string `json:"reference"`
		} `json:"image"`
		PublishedPorts []struct {
			HostAddress   string `json:"hostAddress"`
			HostPort      int    `json:"hostPort"`
			ContainerPort int    `json:"containerPort"`
			Proto         string `json:"proto"`
			Count         int    `json:"count"`
		} `json:"publishedPorts"`
		Mounts *[]struct {
			Source string `json:"source"`
		} `json:"mounts"`
	} `json:"configuration"`
	Status struct {
		State    string `json:"state"`
		Networks []struct {
			Network     string `json:"network"`
			IPv4Address string `json:"ipv4Address"`
		} `json:"networks"`
		StartedDate string `json:"startedDate"`
	} `json:"status"`
}

type jsonNetwork struct {
	ID            string `json:"id"`
	Configuration struct {
		Labels map[string]string `json:"labels"`
	} `json:"configuration"`
	Status struct {
		IPv4Subnet  string `json:"ipv4Subnet"`
		IPv4Gateway string `json:"ipv4Gateway"`
	} `json:"status"`
}

// ParseContainers parses `list --format json` and `inspect`. The runtime output is only partly
// trusted (SECURITY.md §1), so the parser validates IP addresses and ports again.
func ParseContainers(data []byte) ([]Container, error) {
	var raw []jsonContainer
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse container JSON: %w", err)
	}
	out := make([]Container, 0, len(raw))
	for _, r := range raw {
		c, err := r.convert()
		if err != nil {
			return nil, fmt.Errorf("container %s: %w", strconv.Quote(r.ID), err)
		}
		out = append(out, c)
	}
	return out, nil
}

func (r jsonContainer) convert() (Container, error) {
	c := Container{
		ID:     r.ID,
		Image:  r.Configuration.Image.Reference,
		Labels: r.Configuration.Labels,
		State:  parseState(r.Status.State),
	}
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	for _, p := range r.Configuration.PublishedPorts {
		if validate.Port(p.HostPort) != nil || validate.Port(p.ContainerPort) != nil {
			return Container{}, fmt.Errorf("invalid published port %d:%d", p.HostPort, p.ContainerPort)
		}
		if p.Count < 0 || validate.Port(p.HostPort+max(p.Count, 1)-1) != nil || validate.Port(p.ContainerPort+max(p.Count, 1)-1) != nil {
			return Container{}, fmt.Errorf("invalid published port range %d:%d, count %d", p.HostPort, p.ContainerPort, p.Count)
		}
		// The runtime gives lowercase names; accept other letter case, as compose-go does.
		if p.Proto = strings.ToLower(p.Proto); p.Proto == "" {
			p.Proto = "tcp"
		}
		if err := validate.Protocol(p.Proto); err != nil {
			return Container{}, err
		}
		port := Port{HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Proto}
		if p.Count > 1 {
			port.Count = p.Count
		}
		if p.HostAddress != "" {
			ip, err := validate.IP(p.HostAddress)
			if err != nil {
				return Container{}, err
			}
			port.HostIP = ip
		}
		c.Ports = append(c.Ports, port)
	}
	for _, n := range r.Status.Networks {
		a := Attachment{Network: n.Network}
		if n.IPv4Address != "" {
			pfx, err := netip.ParsePrefix(n.IPv4Address)
			if err != nil || !pfx.Addr().Is4() {
				return Container{}, fmt.Errorf("invalid IPv4 address %s", strconv.Quote(n.IPv4Address))
			}
			a.IPv4 = pfx
		}
		c.Networks = append(c.Networks, a)
	}
	if r.Configuration.Mounts != nil {
		c.Mounts = make([]string, 0, len(*r.Configuration.Mounts))
		for _, m := range *r.Configuration.Mounts {
			c.Mounts = append(c.Mounts, m.Source)
		}
	}
	if r.Status.StartedDate != "" {
		if t, err := time.Parse(time.RFC3339, r.Status.StartedDate); err == nil {
			c.Started = t
		}
	}
	return c, nil
}

func parseState(s string) State {
	switch State(s) {
	case StateStopped, StateRunning, StateStopping:
		return State(s)
	}
	return StateUnknown
}

func ParseNetworks(data []byte) ([]Network, error) {
	var raw []jsonNetwork
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse network JSON: %w", err)
	}
	out := make([]Network, 0, len(raw))
	for _, r := range raw {
		n := Network{ID: r.ID, Labels: r.Configuration.Labels}
		if n.Labels == nil {
			n.Labels = map[string]string{}
		}
		if r.Status.IPv4Subnet != "" {
			pfx, err := netip.ParsePrefix(r.Status.IPv4Subnet)
			if err != nil {
				return nil, fmt.Errorf("network %s: invalid subnet %s", strconv.Quote(r.ID), strconv.Quote(r.Status.IPv4Subnet))
			}
			n.Subnet = pfx
		}
		if r.Status.IPv4Gateway != "" {
			gw, err := validate.IP(r.Status.IPv4Gateway)
			if err != nil || !gw.Is4() {
				return nil, fmt.Errorf("network %s: invalid gateway %s", strconv.Quote(r.ID), strconv.Quote(r.Status.IPv4Gateway))
			}
			n.Gateway = gw
		}
		out = append(out, n)
	}
	return out, nil
}

type jsonVolume struct {
	ID            string `json:"id"`
	Configuration struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"configuration"`
}

func ParseVolumes(data []byte) ([]Volume, error) {
	var raw []jsonVolume
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse volume JSON: %w", err)
	}
	out := make([]Volume, 0, len(raw))
	for _, r := range raw {
		name := r.Configuration.Name
		if name == "" {
			name = r.ID
		}
		v := Volume{Name: name, Labels: r.Configuration.Labels}
		if v.Labels == nil {
			v.Labels = map[string]string{}
		}
		out = append(out, v)
	}
	return out, nil
}

var reDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ParseImageDigest reads the digest from `image inspect`. The digest becomes part of a file name, so
// it must have the exact form.
func ParseImageDigest(data []byte) (string, error) {
	var raw []struct {
		Configuration struct {
			Descriptor struct {
				Digest string `json:"digest"`
			} `json:"descriptor"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return "", fmt.Errorf("parse image JSON: %w", err)
	}
	if len(raw) != 1 {
		return "", fmt.Errorf("image inspect gave %d images, want 1", len(raw))
	}
	d := raw[0].Configuration.Descriptor.Digest
	if !reDigest.MatchString(d) {
		return "", fmt.Errorf("invalid image digest %s", strconv.Quote(d))
	}
	return d, nil
}

// ParseImageDigests reads `image list --format json`. It skips a digest without the exact form.
func ParseImageDigests(data []byte) ([]string, error) {
	var raw []struct {
		Configuration struct {
			Descriptor struct {
				Digest string `json:"digest"`
			} `json:"descriptor"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse image JSON: %w", err)
	}
	out := []string{}
	for _, r := range raw {
		if d := r.Configuration.Descriptor.Digest; reDigest.MatchString(d) {
			out = append(out, d)
		}
	}
	return out, nil
}
