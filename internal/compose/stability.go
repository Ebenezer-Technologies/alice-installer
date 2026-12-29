package compose

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// StablePolls is how many polls in a row must find every service ready. At
	// the 3s poll interval this is a 15s window, needed because a service that
	// crashes in a loop looks running, or healthy, for a while after each start.
	StablePolls = 6

	defaultPollInterval = 3 * time.Second
)

// Stability tells healthy services from ones seen between two restarts.
// The zero value is ready to use, for one check.
type Stability struct {
	restarts map[string]int // count of each container when the check first saw it
	streak   int
}

// Observe records one poll and reports whether the services can be called healthy.
func (s *Stability) Observe(services []ServiceHealth) bool {
	if s.restarts == nil {
		s.restarts = map[string]int{}
	}
	ready := len(services) > 0
	for _, service := range services {
		first, seen := s.restarts[logTarget(service)]
		if !seen {
			first = service.Restarts
			s.restarts[logTarget(service)] = first
		}
		if !IsReady(service) || service.Restarts > first {
			ready = false
		}
	}
	if ready {
		s.streak++
	} else {
		s.streak = 0
	}
	return s.streak >= StablePolls
}

// Settling reports that the last polls were good but are not a whole window yet.
func (s *Stability) Settling() bool { return s.streak > 0 && s.streak < StablePolls }

// Failures names each service that is not healthy and how to see its log.
func (s *Stability) Failures(services []ServiceHealth) string {
	var failures []string
	for _, service := range services {
		var problem string
		switch first, seen := s.restarts[logTarget(service)]; {
		case service.State != "running":
			problem = "is " + service.State
		case !IsReady(service):
			problem = "is " + service.Status
		case seen && service.Restarts > first:
			problem = "restarted during the check"
		default:
			continue
		}
		failures = append(failures, fmt.Sprintf("%s %s (log: sudo docker logs %s)", service.Service, problem, logTarget(service)))
	}
	if len(services) == 0 {
		return "no service is listed"
	}
	return strings.Join(failures, "; ")
}

func logTarget(service ServiceHealth) string {
	if service.Container != "" {
		return service.Container
	}
	return service.Service
}

// WaitStable polls until the services are healthy and returns how many there
// are. A window under way when the timeout ends is allowed to finish.
func WaitStable(ctx context.Context, runner ComposeRunner, files []string, envFile string, interval, timeout time.Duration, report func(string)) (int, error) {
	if interval == 0 {
		interval = defaultPollInterval
	}
	var stability Stability
	start := time.Now()
	for {
		services, err := runner.HealthStatus(ctx, files, envFile)
		if err != nil {
			services = nil
		}
		if stability.Observe(services) {
			return len(services), nil
		}
		if time.Since(start) >= timeout && !stability.Settling() {
			if err != nil {
				return 0, fmt.Errorf("services not healthy after %s: %w", timeout, err)
			}
			return 0, fmt.Errorf("services not healthy after %s: %s", timeout, stability.Failures(services))
		}
		switch {
		case err != nil:
			report(fmt.Sprintf("health check error: %v — retrying", err))
		case !stability.Settling():
			report("not yet healthy: " + stability.Failures(services) + " — retrying in " + interval.String())
		case stability.streak == 1:
			report("all ready, checking that they stay so for " + strconv.Itoa(StablePolls) + " checks")
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// addRestarts reads how often Docker restarted each container, which "compose ps" does not say.
func (c *CLICompose) addRestarts(ctx context.Context, statuses []ServiceHealth) error {
	args := []string{"inspect", "--format", "{{.Name}} {{.RestartCount}}"}
	for _, status := range statuses {
		if status.Container != "" {
			args = append(args, status.Container)
		}
	}
	if len(args) == 3 {
		return nil
	}
	stdout, _, err := c.runner.Run(ctx, "docker", args...)
	if err != nil {
		return fmt.Errorf("docker inspect failed: %w", err)
	}
	counts := map[string]int{}
	for _, line := range strings.Split(string(stdout), "\n") {
		name, count, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.Atoi(count); err == nil {
			counts[strings.TrimPrefix(name, "/")] = n
		}
	}
	for i := range statuses {
		statuses[i].Restarts = counts[statuses[i].Container]
	}
	return nil
}
