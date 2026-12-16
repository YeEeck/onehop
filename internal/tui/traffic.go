package tui

import (
	"context"
	"fmt"
	"math"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"onehop/internal/core"
)

// trafficUnits are the 1024-step units a 流量速率 or 累计流量 reading is drawn
// in. The last one covers every value a uint64 of bytes can hold.
var trafficUnits = []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}

// trafficKind says whether a reading is a 流量速率 (bytes per second) or a
// 累计流量 (bytes). It decides the unit suffix and nothing else.
type trafficKind uint8

const (
	trafficRate trafficKind = iota
	trafficTotal
)

// trafficObs is one 实时流量 observation: the update stream still to read and
// the cancel that stops it. Its id lets an update prove which observation it
// belongs to.
type trafficObs struct {
	id      int
	updates <-chan core.TrafficUpdate
	cancel  context.CancelFunc
}

// trafficMsg carries one state of the 实时流量 reading. id ties it to the
// observation that produced it: a cancelled observation's late update must not
// overwrite the reading of the core that replaced it.
type trafficMsg struct {
	id     int
	update core.TrafficUpdate
}

// trafficDoneMsg means an observation's update stream has closed. The last
// state stays on screen: 不支持, 不可用 and 采样中断 are readings too.
type trafficDoneMsg struct{ id int }

// startTraffic begins a fresh 实时流量 observation for the core that just
// started and returns the command that reads its first state. A core that is
// not running has no reading.
func (m *model) startTraffic() tea.Cmd {
	m.stopTraffic()
	if !m.state.Running {
		return nil
	}
	m.trafficID++
	ctx, cancel := context.WithCancel(context.Background())
	obs := &trafficObs{
		id:      m.trafficID,
		updates: m.session.WatchTraffic(ctx),
		cancel:  cancel,
	}
	m.trafficObs = obs
	return nextTrafficCmd(obs)
}

// stopTraffic cancels the current observation and forgets its reading.
func (m *model) stopTraffic() {
	if m.trafficObs != nil {
		m.trafficObs.cancel()
		m.trafficObs = nil
	}
	m.traffic = nil
}

// nextTrafficCmd reads one state out of an observation.
func nextTrafficCmd(obs *trafficObs) tea.Cmd {
	return func() tea.Msg {
		update, ok := <-obs.updates
		if !ok {
			return trafficDoneMsg{id: obs.id}
		}
		return trafficMsg{id: obs.id, update: update}
	}
}

// renderTraffic draws the 实时流量 line that takes the gap between the header
// and the list. An empty string keeps that gap blank: no core, a width that
// cannot hold even the shortest form, or no observation yet.
func (m *model) renderTraffic() string {
	// The reading only describes a running core. Clearing it when a stop or
	// restart begins is the primary rule; this also keeps a reading from
	// outliving a core the session reports as gone.
	if m.traffic == nil || !m.state.Running {
		return ""
	}
	text, style := trafficText(*m.traffic, m.width)
	if text == "" {
		return ""
	}
	return style.Render(text)
}

// trafficText renders one state of the reading at width, returning the plain
// text and the style it is drawn in. The text is "" when even the narrowest
// form does not fit; numbers, units and arrows are never cut.
//
// The line narrows in a fixed order: complete (rates and totals) → the two
// rates (with the 采样中断 mark when interrupted) → for 采样中断 only the mark →
// nothing. The short statuses (等待, 不可用, 不支持) have no shorter form beyond
// themselves.
func trafficText(update core.TrafficUpdate, width int) (string, lipgloss.Style) {
	switch update.State {
	case core.TrafficWaiting:
		return fitTraffic("流量  ↑ —  ↓ —", width), dimStyle
	case core.TrafficUnavailable:
		return fitTraffic("流量  不可用", width), dimStyle
	case core.TrafficUnsupported:
		return fitTraffic("流量  不支持", width), dimStyle
	case core.TrafficLive, core.TrafficInterrupted:
		text := trafficReadingText(update, width)
		if update.State == core.TrafficInterrupted {
			return text, dimStyle
		}
		return text, statusStyle
	default:
		return "", dimStyle
	}
}

// trafficReadingText draws a live or interrupted reading at width. Only a
// reading that is 采样中断 gets the extra 采样中断 mark, and only it may fall
// back to the bare mark when neither the complete line nor the rates fit.
func trafficReadingText(update core.TrafficUpdate, width int) string {
	sample := update.Sample
	rates := fmt.Sprintf("流量  ↑ %s  ↓ %s",
		formatTrafficValue(sample.UpRate, trafficRate),
		formatTrafficValue(sample.DownRate, trafficRate))

	upTotal := unmeasuredMark
	if sample.UpTotal.Reported {
		upTotal = formatTrafficValue(sample.UpTotal.Bytes, trafficTotal)
	}
	downTotal := unmeasuredMark
	if sample.DownTotal.Reported {
		downTotal = formatTrafficValue(sample.DownTotal.Bytes, trafficTotal)
	}
	totals := fmt.Sprintf("累计 ↑ %s  ↓ %s", upTotal, downTotal)

	mark := ""
	if update.State == core.TrafficInterrupted {
		mark = " · 采样中断"
	}

	full := rates + "  ·  " + totals + mark
	if runewidth.StringWidth(full) <= width {
		return full
	}
	if ratesOnly := rates + mark; runewidth.StringWidth(ratesOnly) <= width {
		return ratesOnly
	}
	if update.State == core.TrafficInterrupted {
		if short := "流量  采样中断"; runewidth.StringWidth(short) <= width {
			return short
		}
	}
	return ""
}

// fitTraffic returns text when it fits width and "" when it does not.
func fitTraffic(text string, width int) string {
	if runewidth.StringWidth(text) > width {
		return ""
	}
	return text
}

// formatTrafficValue renders a 实时流量 number with the shared 1024 steps: one
// decimal once a unit is attached and none for pure bytes. kind decides
// whether the unit is a 流量速率 (per second) or a 累计流量. It is never
// converted to bit/s.
func formatTrafficValue(bytes uint64, kind trafficKind) string {
	value := float64(bytes)
	unit := 0
	for value >= 1024 && unit < len(trafficUnits)-1 {
		value /= 1024
		unit++
	}
	// A value just below a unit boundary can round up to 1024.0 at the one
	// decimal it is drawn with. Carry it into the next unit instead of showing
	// a reading that looks like it never stepped by 1024.
	if unit > 0 && unit < len(trafficUnits)-1 && math.Round(value*10) >= 1024*10 {
		value /= 1024
		unit++
	}

	name := trafficUnits[unit]
	if kind == trafficRate {
		name += "/s"
	}
	if unit == 0 {
		// Pure bytes keep their integer form: no decimal point reads as more
		// precise than the engine's own count.
		return fmt.Sprintf("%d %s", bytes, name)
	}
	return fmt.Sprintf("%.1f %s", value, name)
}
