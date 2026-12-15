package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Series read from the filter pods: counters as they are, histograms as _sum and _count
// (the client's own percentiles are better than bucket estimates; the gate's side gives
// the split by phase and dependency).
var scraped = []string{
	"x402_filter_decisions_total",
	"x402_filter_phase_duration_seconds_sum", "x402_filter_phase_duration_seconds_count",
	"x402_dependency_duration_seconds_sum", "x402_dependency_duration_seconds_count",
	"x402_balance_reads_total",
	"process_cpu_seconds_total", // summed over the pods: CPU the filter used, as cores per step
}

// scrape reads /metrics from every address hostport resolves to and sums each series
// across them. Unreachable pods are skipped; the delta line says how many answered.
func scrape(ctx context.Context, hostport string) map[string]float64 {
	if hostport == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil
	}
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return nil
	}
	c := &http.Client{Timeout: 5 * time.Second}
	sums := map[string]float64{"pods": 0, "at": float64(time.Now().UnixNano()) / 1e9}
	for _, a := range addrs {
		resp, err := c.Get("http://" + net.JoinHostPort(a, port) + "/metrics")
		if err != nil {
			continue
		}
		parseMetrics(resp.Body, sums)
		_ = resp.Body.Close()
		sums["pods"]++
	}
	return sums
}

// parseMetrics adds the wanted series of a Prometheus text exposition into sums, keyed by
// name and label set as printed.
func parseMetrics(r interface{ Read([]byte) (int, error) }, sums map[string]float64) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		sp := strings.LastIndexByte(line, ' ')
		if sp < 0 {
			continue
		}
		key := line[:sp]
		name := key
		if i := strings.IndexByte(key, '{'); i >= 0 {
			name = key[:i]
		}
		for _, w := range scraped {
			if name == w {
				if v, err := strconv.ParseFloat(line[sp+1:], 64); err == nil {
					sums[key] += v
				}
				break
			}
		}
	}
}

// metricsDelta is what the gate counted during one step.
type metricsDelta struct {
	Metrics  bool                 `json:"metrics"`
	Step     float64              `json:"step"`
	Pods     float64              `json:"pods"`
	CPUCores float64              `json:"filter_cpu_cores,omitempty"` // all filter pods together, between the scrapes
	Counters map[string]float64   `json:"counters"`
	Timings  map[string]histDelta `json:"timings"` // series without _sum/_count → count, mean
}

type histDelta struct {
	Count  float64 `json:"count"`
	MeanMs float64 `json:"mean_ms"`
}

func delta(step float64, before, after map[string]float64) metricsDelta {
	d := metricsDelta{Metrics: true, Step: step, Pods: after["pods"], Counters: map[string]float64{}, Timings: map[string]histDelta{}}
	for k, v := range after {
		if k == "pods" || k == "at" {
			continue
		}
		dv := v - before[k]
		if dv <= 0 {
			continue
		}
		name, labels, _ := strings.Cut(k, "{")
		switch {
		case strings.HasSuffix(name, "_count"):
			base := strings.TrimSuffix(name, "_count")
			sumKey := base + "_sum"
			if labels != "" {
				sumKey += "{" + labels
				base += "{" + labels
			}
			d.Timings[base] = histDelta{Count: dv, MeanMs: round(1000 * (after[sumKey] - before[sumKey]) / dv)}
		case strings.HasSuffix(name, "_sum"):
		default:
			d.Counters[k] = dv
		}
	}
	if wall := after["at"] - before["at"]; wall > 0 {
		d.CPUCores = round(d.Counters["process_cpu_seconds_total"] / wall)
	}
	return d
}
