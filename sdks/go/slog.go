package lens

import (
	"context"
	"log/slog"
	"time"
)

// Handler returns a slog.Handler that writes to this logger, with its bound fields.
//
// Levels below debug become trace, levels from error+4 up become fatal. Groups become nested objects.
func (l *Logger) Handler() slog.Handler { return &handler{log: l} }

type handler struct {
	log *Logger
	// steps holds the WithAttrs and WithGroup calls in order.
	steps []step
}

type step struct {
	group string
	attrs []slog.Attr
}

func slogLevel(l slog.Level) string {
	switch {
	case l < slog.LevelDebug:
		return "trace"
	case l < slog.LevelInfo:
		return "debug"
	case l < slog.LevelWarn:
		return "info"
	case l < slog.LevelError:
		return "warn"
	case l < slog.LevelError+4:
		return "error"
	}
	return "fatal"
}

func (h *handler) Enabled(_ context.Context, level slog.Level) bool {
	return h.log.enabled(slogLevel(level))
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	attrs := make([]slog.Attr, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	// Built from the innermost group outwards, so that empty groups disappear.
	fields := attrsToFields(attrs)
	for i := len(h.steps) - 1; i >= 0; i-- {
		s := h.steps[i]
		if s.group == "" {
			fields = merge(attrsToFields(s.attrs), fields)
		} else if len(fields) > 0 {
			fields = Fields{s.group: fields}
		}
	}
	at := r.Time
	if at.IsZero() {
		at = time.Now()
	}
	h.log.log(ctx, at, slogLevel(r.Level), r.Message, []Fields{fields})
	return nil
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	return h.with(step{attrs: attrs})
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.with(step{group: name})
}

func (h *handler) with(s step) *handler {
	return &handler{log: h.log, steps: append(h.steps[:len(h.steps):len(h.steps)], s)}
}

// attrsToFields drops empty attributes and groups, and inlines groups without a name.
func attrsToFields(attrs []slog.Attr) Fields {
	f := make(Fields, len(attrs))
	for _, a := range attrs {
		if a.Value.Kind() != slog.KindGroup && a.Value.Kind() != slog.KindLogValuer {
			if a.Key != "" || a.Value.Any() != nil {
				f[a.Key] = a.Value.Any()
			}
			continue
		}
		v := resolve(a.Value)
		if v.Kind() != slog.KindGroup {
			f[a.Key] = v.Any()
			continue
		}
		group := attrsToFields(v.Group())
		if a.Key == "" {
			for k, v := range group {
				f[k] = v
			}
		} else if len(group) > 0 {
			f[a.Key] = group
		}
	}
	return f
}

func resolve(v slog.Value) (out slog.Value) {
	defer func() {
		if recover() != nil {
			out = slog.StringValue("[unserializable]")
		}
	}()
	return v.Resolve()
}
