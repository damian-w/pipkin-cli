package pipkin

import (
	"context"
	"strings"
	"time"
)

type claudeAgent struct {
	SessionID, Kind, Status string
	PID                     int
}

func collectClaudeTasks(ctx context.Context) TaskProvider {
	start := time.Now()
	var rows []claudeAgent
	if exit, err := claudeLocal(ctx, &rows, "agents", "--json"); err != nil || exit != 0 || lastWake().After(start) {
		return TaskProvider{Coverage: "unavailable"}
	}
	return claudeTasks(rows)
}

func (a claudeAgent) interactive() bool {
	// Even a one-shot query for usage appears as an interactive session.
	return a.Kind == "interactive" && a.SessionID != "" && !strings.HasPrefix(a.SessionID, usageSessionPrefix)
}

func claudeTasks(rows []claudeAgent) TaskProvider {
	// Avoid counting two sessions for a reused PID. The common task normalizer
	// reconciles duplicate session IDs and conflicting status reports.
	pids := make(map[int]string)
	for _, a := range rows {
		if a.interactive() && a.PID > 0 {
			if id, ok := pids[a.PID]; ok && id != a.SessionID {
				pids[a.PID] = ""
			} else {
				pids[a.PID] = a.SessionID
			}
		}
	}
	p := TaskProvider{Coverage: "partial"}
	for _, a := range rows {
		if !a.interactive() || a.PID > 0 && pids[a.PID] == "" {
			continue
		}
		status := "unknown"
		switch a.Status {
		case "busy", "shell":
			status = "working"
		case "waiting":
			status = "needs_attention"
		case "idle":
			status = "idle"
		}
		p.Tasks = append(p.Tasks, Task{ID: taskOpaqueID("claude", a.SessionID), Status: status})
	}
	return p
}
