package project

import (
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
)

// Compose defaults (the same as Docker).
const (
	DefaultHealthInterval      = 30 * time.Second
	DefaultHealthTimeout       = 30 * time.Second
	DefaultHealthRetries       = 3
	DefaultHealthStartInterval = 5 * time.Second
	maxHealthDuration          = time.Hour // SECURITY.md §4
	maxHealthRetries           = 100
)

// HealthCheck runs Test with `container exec` (D10). The tool cannot read a check that is in the image.
type HealthCheck struct {
	Test          []string      `json:"test"`
	Interval      time.Duration `json:"interval"`
	Timeout       time.Duration `json:"timeout"`
	Retries       int           `json:"retries"`
	StartPeriod   time.Duration `json:"start_period"`
	StartInterval time.Duration `json:"start_interval"`
}

// normaliseHealth gives nil if the check is disabled or not set.
func normaliseHealth(h *types.HealthCheckConfig, find func(Severity, string, string)) (*HealthCheck, error) {
	if h == nil || h.Disable {
		return nil, nil
	}
	var test []string
	switch {
	case len(h.Test) == 0:
		find(Warning, "healthcheck", "a check without test uses the check of the image, which is not supported; no check runs")
		return nil, nil
	case h.Test[0] == "NONE":
		return nil, nil
	case h.Test[0] == "CMD" && len(h.Test) > 1:
		test = append(test, h.Test[1:]...)
	case h.Test[0] == "CMD-SHELL" && len(h.Test) > 1:
		test = []string{"/bin/sh", "-c", strings.Join(h.Test[1:], " ")}
	default:
		return nil, Errorf("healthcheck test %s: it must start with CMD, CMD-SHELL or NONE", strconv.Quote(strings.Join(h.Test, " ")))
	}
	if test[0] == "" || strings.HasPrefix(test[0], "-") {
		return nil, Errorf("healthcheck command %s must not be empty or start with '-'", strconv.Quote(test[0]))
	}
	for _, a := range test {
		if strings.IndexByte(a, 0) >= 0 {
			return nil, Errorf("healthcheck argument %s contains a NUL byte", strconv.Quote(a))
		}
	}
	hc := &HealthCheck{Test: test, Interval: DefaultHealthInterval, Timeout: DefaultHealthTimeout,
		Retries: DefaultHealthRetries, StartInterval: DefaultHealthStartInterval}
	for _, d := range []struct {
		name string
		in   *types.Duration
		out  *time.Duration
		zero bool // zero is permitted
	}{
		{"interval", h.Interval, &hc.Interval, false},
		{"timeout", h.Timeout, &hc.Timeout, false},
		{"start_period", h.StartPeriod, &hc.StartPeriod, true},
		{"start_interval", h.StartInterval, &hc.StartInterval, false},
	} {
		if d.in == nil {
			continue
		}
		v := time.Duration(*d.in)
		if v < 0 || v > maxHealthDuration || (v == 0 && !d.zero) {
			return nil, Errorf("healthcheck %s %v: it must be more than 0 and 1h or less", d.name, v)
		}
		*d.out = v
	}
	if h.Retries != nil {
		if *h.Retries == 0 || *h.Retries > maxHealthRetries {
			return nil, Errorf("healthcheck retries %d: it must be from 1 to %d", *h.Retries, maxHealthRetries)
		}
		hc.Retries = int(*h.Retries)
	}
	return hc, nil
}

// HealthFromImage changes the Healthcheck of an image config into a check, with the same rules as a
// check from the Compose file. The image is untrusted input. A duration of 0 means the default.
func HealthFromImage(test []string, interval, timeout, startPeriod, startInterval time.Duration, retries int) (*HealthCheck, error) {
	h := &types.HealthCheckConfig{Test: test}
	for _, d := range []struct {
		v   time.Duration
		out **types.Duration
	}{{interval, &h.Interval}, {timeout, &h.Timeout}, {startPeriod, &h.StartPeriod}, {startInterval, &h.StartInterval}} {
		if d.v != 0 {
			v := types.Duration(d.v)
			*d.out = &v
		}
	}
	if retries != 0 {
		if retries < 0 {
			return nil, Errorf("healthcheck retries %d: it must be from 1 to %d", retries, maxHealthRetries)
		}
		r := uint64(retries)
		h.Retries = &r
	}
	return normaliseHealth(h, func(Severity, string, string) {})
}
