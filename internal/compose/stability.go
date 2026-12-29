package compose

import (
	"context"
	"fmt"
	"slices"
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

	// DefaultVerifyTimeout is how long install, update and migration wait for
	// healthy services: the first database migrations alone can take a minute.
	DefaultVerifyTimeout = 5 * time.Minute
)

// Stability tells healthy services from ones seen between two restarts.
// The zero value is ready to use, for one check.
type Stability struct {
	first, last map[string]int  // restart count of each container at the first and the latest poll
	restarted   map[string]bool // whose count grew at the latest poll
	streak      int
}

// Observe records one poll and reports whether the services can be called healthy.
// A restart is not held against a service: it only starts the window again.
func (s *Stability) Observe(services []ServiceHealth) bool {
	if s.first == nil {
		s.first, s.last, s.restarted = map[string]int{}, map[string]int{}, map[string]bool{}
	}
	ready := len(services) > 0
	for _, service := range services {
		key := logTarget(service)
		if _, seen := s.first[key]; !seen {
			s.first[key], s.last[key] = service.Restarts, service.Restarts
		}
		s.restarted[key] = service.Restarts > s.last[key]
		s.last[key] = service.Restarts
		if !IsReady(service) || s.restarted[key] {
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
		key := logTarget(service)
		var problems []string
		switch {
		case service.State != "running":
			problems = append(problems, "is "+service.State)
		case !IsReady(service):
			problems = append(problems, "is "+service.Status)
		case !s.restarted[key]:
			continue
		}
		if times := s.last[key] - s.first[key]; times > 0 {
			problems = append(problems, fmt.Sprintf("restarted during the check (restarts: %d)", times))
		}
		failures = append(failures, fmt.Sprintf("%s %s (log: sudo docker logs %s)", service.Service, strings.Join(problems, ", "), key))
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
// are. A window under way when the timeout ends is allowed to finish. A zero
// interval or timeout means the default.
func WaitStable(ctx context.Context, runner ComposeRunner, files []string, envFile string, interval, timeout time.Duration, report func(string)) (int, error) {
	if interval == 0 {
		interval = defaultPollInterval
	}
	if timeout == 0 {
		timeout = DefaultVerifyTimeout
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

// onlyConfigured drops the containers of services that the compose files no
// longer have, which "ps --all" still lists.
func (c *CLICompose) onlyConfigured(ctx context.Context, files []string, envFile string, statuses []ServiceHealth) ([]ServiceHealth, error) {
	if len(statuses) == 0 {
		return statuses, nil
	}
	stdout, _, err := c.runner.Run(ctx, "docker", baseArgs(files, envFile, "config", "--services")...)
	if err != nil {
		return nil, fmt.Errorf("docker compose config failed: %w", err)
	}
	configured := map[string]bool{}
	for _, name := range strings.Fields(string(stdout)) {
		configured[name] = true
	}
	return slices.DeleteFunc(statuses, func(status ServiceHealth) bool { return !configured[status.Service] }), nil
}
