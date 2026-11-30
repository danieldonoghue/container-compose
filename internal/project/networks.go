package project

import (
	"fmt"
	"sort"
	"strconv"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// Network is a network of the project. The tool never makes or deletes an external network.
type Network struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	External bool   `json:"external,omitempty"`
	Internal bool   `json:"internal,omitempty"` // host only: no access to external networks
}

func projectNetworks(tp *types.Project) ([]Network, []Finding, error) {
	var nets []Network
	var fs []Finding
	for _, key := range sortedKeys(tp.Networks) {
		nc := tp.Networks[key]
		if err := validate.NetworkName(nc.Name); err != nil {
			return nil, nil, Errorf("network %s: %v", strconv.Quote(key), err)
		}
		field := "networks." + key
		add := func(sev Severity, msg string) {
			fs = append(fs, Finding{Severity: sev, Field: field, Message: msg})
		}
		if nc.Driver != "" && nc.Driver != "bridge" {
			add(Failure, fmt.Sprintf("driver %s is not supported", strconv.Quote(nc.Driver)))
		}
		if len(nc.DriverOpts) > 0 {
			add(Failure, "driver_opts are not supported")
		}
		if nc.Ipam.Driver != "" || len(nc.Ipam.Config) > 0 || len(nc.Ipam.Options) > 0 {
			add(Failure, "ipam is not supported; the runtime selects the subnet")
		}
		if len(nc.Labels) > 0 {
			add(Warning, "labels are not supported")
		}
		if nc.EnableIPv6 != nil && *nc.EnableIPv6 {
			add(Warning, "enable_ipv6 is not supported; the runtime gives each network an IPv6 subnet")
		}
		if nc.EnableIPv4 != nil && !*nc.EnableIPv4 {
			add(Failure, "enable_ipv4: false is not supported")
		}
		nets = append(nets, Network{Key: key, Name: nc.Name, External: bool(nc.External), Internal: nc.Internal})
	}
	sort.Slice(nets, func(i, j int) bool { return nets[i].Key < nets[j].Key })
	return nets, fs, nil
}

// serviceNetworks gives the network names in the sequence for the runtime: the highest priority
// first, then by key. The runtime publishes ports only on the first network (APPLE_CONTAINER.md §4).
// It also gives the aliases of the service on each network, by network name.
func serviceNetworks(s types.ServiceConfig, nets map[string]Network, find func(Severity, string, string)) ([]string, map[string][]string, map[string]string, error) {
	aliases := map[string][]string{}
	macs := map[string]string{}
	type entry struct {
		key      string
		priority int
	}
	var entries []entry
	for key, cfg := range s.Networks {
		if _, ok := nets[key]; !ok {
			return nil, nil, nil, Errorf("network %s is not in the top-level networks", strconv.Quote(key))
		}
		e := entry{key: key}
		if cfg != nil {
			e.priority = cfg.Priority
			q := strconv.Quote(key)
			if cfg.Ipv4Address != "" || cfg.Ipv6Address != "" || len(cfg.LinkLocalIPs) > 0 {
				find(Failure, "networks", fmt.Sprintf("network %s: a fixed address is not supported; the runtime gives a new address at each start", q))
			}
			if cfg.InterfaceName != "" || len(cfg.DriverOpts) > 0 {
				find(Failure, "networks", fmt.Sprintf("network %s: interface_name and driver_opts are not supported", q))
			}
			if cfg.MacAddress != "" {
				mac, err := validate.MAC(cfg.MacAddress)
				if err != nil {
					return nil, nil, nil, err
				}
				macs[nets[key].Name] = mac
			}
			for _, a := range cfg.Aliases {
				if err := validate.Hostname(a); err != nil {
					return nil, nil, nil, err
				}
				aliases[nets[key].Name] = append(aliases[nets[key].Name], a)
			}
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority > entries[j].priority
		}
		return entries[i].key < entries[j].key
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, nets[e.key].Name)
	}
	for n := range aliases {
		sort.Strings(aliases[n])
	}
	return out, aliases, macs, nil
}
