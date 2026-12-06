package tools

import (
	"fmt"
	"time"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

type timeWindow struct{ start, end *time.Time }

func parseWindow(args map[string]any, startName, endName string) (timeWindow, error) {
	bound := func(name string) (*time.Time, error) {
		if _, supplied := args[name]; !supplied {
			return nil, nil
		}
		t, err := time.Parse(time.RFC3339Nano, engine.ArgString(args, name, ""))
		if err != nil {
			return nil, fmt.Errorf("%s must be an RFC3339 timestamp with a time zone", name)
		}
		return &t, nil
	}
	var w timeWindow
	var err error
	if w.start, err = bound(startName); err != nil {
		return w, err
	}
	if w.end, err = bound(endName); err != nil {
		return w, err
	}
	if w.start != nil && w.end != nil && !w.end.After(*w.start) {
		return w, fmt.Errorf("%s must be later than %s", endName, startName)
	}
	return w, nil
}

func (w timeWindow) contains(t time.Time) bool {
	return (w.start == nil || !t.Before(*w.start)) && (w.end == nil || t.Before(*w.end))
}
