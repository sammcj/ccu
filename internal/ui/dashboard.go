package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sammcj/ccu/internal/analysis"
	"github.com/sammcj/ccu/internal/models"
	"github.com/sammcj/ccu/internal/oauth"
	"github.com/sammcj/ccu/internal/pricing"
)

// Column positions (1-based) where each formatRow column starts
const (
	colPosLabel  = 5  // Column where label starts (after emoji)
	colPosBar    = 27 // Column where progress bar starts
	colPosValue  = 74 // Column where value starts (after 47-char bar)
	colPosSuffix = 86 // Column where suffix starts
)

// formatRow creates a consistently formatted progress bar row, padding each
// column with spaces to its start position. Bubble Tea's cell renderer drops
// cursor movement sequences, so padding is the only way to align columns.
// Row emoji must be 2 cells wide in every width method: emoji presentation
// characters with no variation selector (U+FE0F), which the renderer counts
// as 1 cell where the terminal lacks grapheme width support (mode 2027).
// A column that overruns the next start keeps a one-space gap.
func formatRow(emoji, label, bar, value, suffix string) string {
	var b strings.Builder
	padTo := func(col int) {
		b.WriteString(strings.Repeat(" ", max(col-1-ansi.StringWidth(b.String()), 1)))
	}
	b.WriteString(emoji)
	padTo(colPosLabel)
	b.WriteString(label)
	padTo(colPosBar)
	b.WriteString(bar)
	padTo(colPosValue)
	b.WriteString(value)
	if suffix != "" {
		padTo(colPosSuffix)
		b.WriteString(suffix)
	}
	return b.String()
}

// renderBar builds a progress bar of the given total width (including the
// surrounding brackets), filled proportionally to percent and clamped to [0, 100].
func renderBar(percent float64, width int) string {
	filled := max(min(int((percent/100)*float64(width-2)), width-2), 0)
	return "[" + strings.Repeat("█", filled) + strings.Repeat("░", width-2-filled) + "]"
}

// dayOrdinalSuffix returns the English ordinal suffix for a day number (st, nd, rd, th).
func dayOrdinalSuffix(day int) string {
	switch {
	case day == 11 || day == 12 || day == 13:
		return "th"
	case day%10 == 1:
		return "st"
	case day%10 == 2:
		return "nd"
	case day%10 == 3:
		return "rd"
	default:
		return "th"
	}
}

// DashboardData contains all data needed to render the dashboard
type DashboardData struct {
	Config                 *models.Config
	Limits                 models.Limits
	CurrentSession         *models.SessionBlock
	AllSessions            []models.SessionBlock
	OAuthData              *oauth.UsageData // Optional OAuth-fetched data
	OAuthUnavailableReason string           // Reason OAuth is unavailable (for fallback display)
	UsageSourceNote        string           // Set when OAuthData isn't live, e.g. its source and age
	Width                  int              // Terminal width in columns; 0 disables line clipping
	Height                 int              // Rows available; 0 disables fitting to height
	Advanced               bool             // Show detail toggled by the 'a' key, e.g. the 1H cache cost comparison
}

// RenderDashboard renders the realtime dashboard in a single-column layout
func RenderDashboard(data DashboardData) string {
	if data.CurrentSession == nil {
		return WarningStyle.Render("No active session found\n\nPress q or Ctrl-C to exit")
	}

	now := time.Now()
	var output []string
	// Rows dropped first, bottom up, when the terminal is too short
	optional := map[int]bool{}

	const barWidth = 45

	// Weekly usage (if enabled) -- OAuth-only, no JSONL fallback. The combined seven_day
	// field is always present; per-model rows appear when the API includes them.
	if data.Config.ShowWeekly && data.OAuthData != nil {
		output = append(output, renderWeeklyUsageFromOAuth(data.OAuthData, data.Limits, barWidth)...)
		// Cache hit rate over the last 7 days (sourced from JSONL — OAuth has no cache breakdown)
		if line := renderWeeklyCacheHitRate(data.AllSessions, now, barWidth); line != "" {
			output = append(output, line)
		}
	}

	// Calculate burn rates (tokens and cost)
	burnRate := analysis.CalculateBurnRate(data.AllSessions, now)
	costBurnRate := analysis.CalculateHourlyCostBurnRate(data.AllSessions, now)

	// Get session reset time for burn rate display
	// (zero, and so hidden, on plans without a session limit)
	var sessionResetTime time.Time
	switch {
	case data.OAuthData != nil:
		_, sessionResetTime, _ = data.OAuthData.EffectiveFiveHour(now)
	case data.CurrentSession != nil && !data.Limits.NoSessionLimit:
		sessionResetTime = data.CurrentSession.EndTime
	}

	// Burn rate rows (token and cost)
	output = append(output, renderBurnRates(burnRate, costBurnRate, data.Limits, barWidth, sessionResetTime)...)

	rowLabel := sessionRowLabel(data, now)

	// Session cache hit rate — JSONL-derived, available regardless of OAuth status
	if line := renderSessionCacheHitRate(data.CurrentSession, rowLabel, barWidth, data.Advanced); line != "" {
		output = append(output, line)
	}

	// Get session distribution for appending to session usage line
	sessionDistribution := getSessionDistributionString(data.CurrentSession)

	// If OAuth available, show OAuth-based session metrics; otherwise degraded fallback
	if data.OAuthData != nil {
		if data.OAuthData.HasSessionLimit() {
			output = append(output, renderSessionMetricsFromOAuth(data.OAuthData, sessionDistribution, barWidth, now)...)
		} else {
			output = append(output, renderSessionActivity(data.CurrentSession, rowLabel, sessionDistribution))
		}
		if data.UsageSourceNote != "" {
			dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#666666"))
			optional[len(output)] = true
			output = append(output, dimStyle.Render("  ("+data.UsageSourceNote+")"))
		}
	} else {
		activityRow := renderSessionActivity(data.CurrentSession, rowLabel, sessionDistribution)
		output = append(output, renderSessionFallback(activityRow, data.CurrentSession, now, data.OAuthUnavailableReason, !data.Limits.NoSessionLimit)...)
	}

	optional[len(output)] = true
	output = append(output, "") // Blank line before prediction

	// Prediction -- OAuth-only
	if data.OAuthData != nil {
		prediction, onlyUpdated := renderPredictionWithOAuth(data.OAuthData, data.CurrentSession, now, data.Config.ShowWeekly)
		optional[len(output)] = onlyUpdated
		output = append(output, prediction)
	}

	// Limit warnings -- OAuth-only
	if data.OAuthData != nil {
		warning := renderOAuthLimitWarning(data.OAuthData, now)
		if warning != "" {
			output = append(output, warning)
		}
	}

	if notice := renderEstimatedPricingNotice(data.AllSessions); notice != "" {
		output = append(output, notice)
	}

	for i, line := range output {
		output[i] = clipRow(line, data.Width)
	}
	return strings.Join(dropOptionalRows(output, optional, data.Height), "\n")
}

// dropOptionalRows removes optional rows, bottom up, until the rows fit in
// height. Bubbletea keeps the last rows of a view taller than the terminal, so
// an overflow would otherwise cut the top rows. Height 0 means unknown.
func dropOptionalRows(rows []string, optional map[int]bool, height int) []string {
	if height <= 0 {
		return rows
	}
	count := 0
	for _, row := range rows {
		count += strings.Count(row, "\n") + 1
	}
	for i := len(rows) - 1; i >= 0 && count > height; i-- {
		if optional[i] {
			count -= strings.Count(rows[i], "\n") + 1
			rows = slices.Delete(rows, i, i+1)
		}
	}
	return rows
}

// clipRow keeps each line of a rendered row within the terminal width,
// marking the cut with "…". The renderer would otherwise cut the line at the
// edge with no marker. Width 0 means unknown: no clip.
func clipRow(row string, width int) string {
	if width <= 0 {
		return row
	}
	lines := strings.Split(row, "\n")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	return strings.Join(lines, "\n")
}

// renderEstimatedPricingNotice warns when a session used a model CCU has no
// published rate for. A version of a known family (a Fable newer than the
// pricing table) is costed at that family's standing rate, so the notice names
// the rate that stood in. An unrecognised model gets the Sonnet fallback, which
// is a guess, and the notice says so.
func renderEstimatedPricingNotice(sessions []models.SessionBlock) string {
	var used []string
	for _, session := range sessions {
		for model := range session.PerModelStats {
			used = append(used, model)
		}
	}

	var lines []string
	for _, e := range pricing.EstimatedModels(used) {
		if e.Family == "" {
			lines = append(lines, fmt.Sprintf(
				"❗ No published pricing for %s - its costs are estimates.", e.Model))
			continue
		}
		lines = append(lines, fmt.Sprintf(
			"❗ No published pricing for %s - using current %s family rates.",
			e.Model, familyLabel(e.Family)))
	}
	if len(lines) == 0 {
		return ""
	}
	return WarningStyle.Render(strings.Join(lines, "\n"))
}

// familyLabel renders a models.ModelFamilies entry for display ("opus" → "Opus").
func familyLabel(family string) string {
	return strings.ToUpper(family[:1]) + family[1:]
}

// getSessionDistributionString returns just the distribution part without the label
// Uses cost-based distribution as this is more meaningful than token counts
// (e.g., Haiku is cheap so high token counts don't reflect actual usage impact)
func getSessionDistributionString(session *models.SessionBlock) string {
	if session == nil {
		return ""
	}

	// Calculate cost distribution from per-model aggregates (accumulated at ingest)
	totalCost := 0.0
	for _, stats := range session.PerModelStats {
		totalCost += stats.CostUSD
	}

	if totalCost == 0 {
		return ""
	}

	// Create sorted list of models
	type modelData struct {
		name    string
		percent float64
	}

	var sortedModels []modelData
	for model, stats := range session.PerModelStats {
		if stats.CostUSD > 0 {
			percent := (stats.CostUSD / totalCost) * 100
			sortedModels = append(sortedModels, modelData{
				name:    model,
				percent: percent,
			})
		}
	}

	// Sort by percentage descending (highest usage first)
	slices.SortFunc(sortedModels, func(a, b modelData) int {
		if a.percent > b.percent {
			return -1
		} else if a.percent < b.percent {
			return 1
		}
		return 0
	})

	// Build distribution string (without label) with colour-coded model names
	var parts []string
	for _, m := range sortedModels {
		modelName := FormatModelNameSimple(m.name)
		modelStyle := GetModelStyle(m.name)
		colouredModel := modelStyle.Render(modelName)
		parts = append(parts, fmt.Sprintf("%s: %.1f%%", colouredModel, m.percent))
	}

	return "[" + strings.Join(parts, ", ") + "]"
}

// sessionCache1hString returns the share of the session's cache writes that
// went to the 1-hour cache, and what the session cost against the 5-minute
// cache: "[1H Cache: 100% (+$11.75 of $124.72 vs 5m)]". When subagents wrote to
// the 1-hour cache, their share of the comparison follows on its own:
// "(... vs 5m; agents +$0.50 of $30.10)". It returns "" with no cache writes, and
// leaves out the comparison with no 1-hour writes to judge, or unless advanced.
func sessionCache1hString(session *models.SessionBlock, advanced bool) string {
	if session == nil {
		return ""
	}
	var all models.ModelStats
	for _, stats := range session.PerModelStats {
		all.CacheCreationTokens += stats.CacheCreationTokens
		all.CacheCreation1hTokens += stats.CacheCreation1hTokens
		all.CostUSD += stats.CostUSD
		all.CostUSD5mCache += stats.CostUSD5mCache
	}
	if all.CacheCreationTokens == 0 {
		return ""
	}
	// Label coloured like the model names beside it, in the theme's muted purple
	label := lipgloss.NewStyle().Foreground(ColorMuted).Render("1H Cache")
	out := fmt.Sprintf("%s: %.0f%%", label, float64(all.CacheCreation1hTokens)/float64(all.CacheCreationTokens)*100)
	if vs5m := cache1hVs5m(all); advanced && vs5m != "" {
		out += " (" + vs5m + " vs 5m"
		if agents := cache1hVs5m(session.SubagentStats); agents != "" {
			out += "; agents " + agents
		}
		out += ")"
	}
	return "[" + out + "]"
}

// cache1hVs5m renders what the 1-hour cache cost against the 5-minute cache,
// "+$11.75 of $124.72", or "" with nothing to compare.
func cache1hVs5m(stats models.ModelStats) string {
	if stats.CacheCreation1hTokens == 0 || stats.CostUSD5mCache <= 0 {
		return ""
	}
	extra := stats.CostUSD - stats.CostUSD5mCache
	sign := "+"
	if extra < 0 {
		sign = "-"
	}
	style := cacheEfficiencyStyle(-extra / stats.CostUSD5mCache * 100)
	return fmt.Sprintf("%s of $%.2f", style.Render(fmt.Sprintf("%s$%.2f", sign, math.Abs(extra))), stats.CostUSD)
}

// cacheEfficiencyStyle colours the 1-hour cache saving: green when it paid
// off, amber when it cost a little more than the 5-minute cache, orange when it
// cost 5% or more.
func cacheEfficiencyStyle(saving float64) lipgloss.Style {
	colour := ColorSuccess
	switch {
	case saving <= -5:
		colour = ColorPercent70
	case saving < 0:
		colour = ColorPercent60
	}
	return lipgloss.NewStyle().Foreground(colour)
}

// renderBurnRates renders the token and cost burn rate rows
func renderBurnRates(tokenBurnRate, costBurnRate float64, limits models.Limits, barWidth int, sessionResetTime time.Time) []string {
	// Calculate what percentage of limit the burn rate represents
	// For a reasonable scale, let's assume max comfortable burn rate is hitting limit in 2 hours
	// So: maxBurnRate = limit / 120 minutes

	// Token burn rate percentage (green at low, red at high)
	tokenMaxRate := 0.0
	if limits.CostLimitUSD > 0 {
		// Use cost as primary metric; estimate ~3000 tokens per dollar for rough scaling
		tokenMaxRate = (limits.CostLimitUSD * 3000) / 120.0 // tokens per minute to hit limit in 2 hours
	}

	tokenPercent := 0.0
	if tokenMaxRate > 0 && tokenBurnRate > 0 {
		tokenPercent = (tokenBurnRate / tokenMaxRate) * 100
		if tokenPercent > 100 {
			tokenPercent = 100
		}
	}

	// Cost burn rate percentage
	costMaxRate := 0.0
	if limits.CostLimitUSD > 0 {
		costMaxRate = limits.CostLimitUSD / 120.0 // dollars per minute to hit limit in 2 hours
	}

	costPercent := 0.0
	if costMaxRate > 0 && costBurnRate > 0 {
		costPercent = (costBurnRate / costMaxRate) * 100
		if costPercent > 100 {
			costPercent = 100
		}
	}

	// Create normal sized bars for each metric
	// First bar aligns with other bars, second starts where second column info starts
	tokenBar := renderBar(tokenPercent, barWidth)
	tokenStyle := GetPercentageStyle(tokenPercent)

	costBar := renderBar(costPercent, barWidth)
	costStyle := GetPercentageStyle(costPercent)

	// Cost burn rate in dollars per hour for readability
	costPerHour := costBurnRate * 60.0

	// Colourise the burn rate values to match bar colours
	tokenValueStyle := GetPercentageStyle(tokenPercent)
	costValueStyle := GetPercentageStyle(costPercent)

	// Session reset time
	resetStr := ""
	if !sessionResetTime.IsZero() {
		whiteStyle := lipgloss.NewStyle().Foreground(ColorWhite)
		resetStr = whiteStyle.Render(fmt.Sprintf("[Resets: %s]", sessionResetTime.Local().Format("3:04 PM")))
	}

	// Format using formatRow for consistent alignment
	tokenLine := formatRow(
		"🔥",
		"Burn Rate - Tokens:",
		tokenStyle.Render(tokenBar),
		tokenValueStyle.Render(fmt.Sprintf("%.0f/min", tokenBurnRate)),
		"",
	)
	costLine := formatRow(
		"💸",
		"Burn Rate - Cost:",
		costStyle.Render(costBar),
		costValueStyle.Render(fmt.Sprintf("$%.2f/hr", costPerHour)),
		resetStr,
	)
	return []string{tokenLine, costLine}
}

// Helper functions

// FormatModelNameSimple returns simplified model names for display.
// Converts full API names like "claude-opus-4-5-20251101" to "Opus 4.5".
// Exported so modelcheck can verify new models render with a friendly name.
func FormatModelNameSimple(model string) string {
	name := strings.TrimPrefix(model, "claude-")

	// Remove date suffix if present (8-digit date like -20251101)
	parts := strings.Split(name, "-")
	if len(parts) > 0 {
		last := parts[len(parts)-1]
		if len(last) == 8 && isNumeric(last) {
			parts = parts[:len(parts)-1]
			name = strings.Join(parts, "-")
		}
	}

	// Find model family and extract version. Sourced from models.ModelFamilies so
	// a new family is named in one place rather than two.
	for _, family := range models.ModelFamilies {
		if strings.Contains(name, family) {
			_, after, _ := strings.Cut(name, family)
			afterFamily := strings.TrimPrefix(after, "-")

			// Convert version dashes to dots (e.g., "4-5" -> "4.5")
			version := strings.ReplaceAll(afterFamily, "-", ".")

			familyName := familyLabel(family)
			if version != "" {
				return familyName + " " + version
			}
			return familyName
		}
	}

	return model
}

// isNumeric checks if a string contains only digits
func isNumeric(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) > 0
}

// sessionRowLabel names the JSONL session block in row labels. Plans without a
// session limit have no session to speak of, so the block is named for the time
// it covers. A block that has ended no longer covers the last 5 hours. OAuth data
// outranks the plan, which defaults to max5 when the tier is unknown.
func sessionRowLabel(data DashboardData, now time.Time) string {
	noSessionLimit := data.Limits.NoSessionLimit
	if data.OAuthData != nil {
		noSessionLimit = !data.OAuthData.HasSessionLimit()
	}
	if noSessionLimit && data.CurrentSession.EndTime.After(now) {
		return "Last 5h"
	}
	return "Session"
}

// renderSessionActivity renders the session's raw cost, message count and model
// distribution from JSONL data
func renderSessionActivity(session *models.SessionBlock, rowLabel, sessionDistribution string) string {
	whiteStyle := lipgloss.NewStyle().Foreground(ColorWhite)
	activity := whiteStyle.Render(fmt.Sprintf("$%.2f", session.CostUSD)) + " | " +
		whiteStyle.Render(fmt.Sprintf("%d messages", session.MessageCount))
	return formatRow("💸", rowLabel+":", activity, "", sessionDistribution)
}

// renderSessionFallback renders degraded session info when OAuth is unavailable.
// Shows session activity and time before reset but no progress bars or
// percentages (those require OAuth for accurate limits). showReset is false on
// plans without a session limit.
func renderSessionFallback(activityRow string, session *models.SessionBlock, now time.Time, oauthReason string, showReset bool) []string {
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#666666"))
	whiteStyle := lipgloss.NewStyle().Foreground(ColorWhite)
	lines := []string{activityRow}

	// Time before reset (still computable from JSONL session blocks)
	remaining := session.RemainingDuration(now)
	if showReset && remaining > 0 {
		lines = append(lines, formatRow("⏳", "Time before reset:",
			whiteStyle.Render(fmt.Sprintf("%.1f hours remaining", remaining.Hours())), "", ""))
	} else if session.EndTime.Before(now) {
		lines = append(lines, dimStyle.Render("  (session data is from a previous session - run Claude Code to refresh)"))
	}

	// OAuth unavailable notice
	notice := "OAuth unavailable - usage percentages unavailable"
	if oauthReason != "" {
		notice = fmt.Sprintf("OAuth unavailable: %s", oauthReason)
	}
	lines = append(lines, dimStyle.Render(fmt.Sprintf("  (%s)", notice)))

	return lines
}

// weeklyUsageRow renders one weekly usage row with the shared green-to-red
// gradient applied to both the bar and the percentage.
func weeklyUsageRow(label string, percent float64, suffix string, barWidth int) string {
	style := GetPercentageStyle(percent)
	return formatRow(
		"📅",
		label,
		style.Render(renderBar(percent, barWidth)),
		style.Render(fmt.Sprintf("%.1f%%", percent)),
		suffix,
	)
}

// weeklyResetSuffix formats a weekly reset time as "[Resets: Mon 3:04 PM]".
// Returns empty string when the reset time cannot be parsed.
func weeklyResetSuffix(resetsAt string) string {
	resetTime, err := oauth.ParseResetTime(resetsAt)
	if err != nil {
		return ""
	}
	whiteStyle := lipgloss.NewStyle().Foreground(ColorWhite)
	return whiteStyle.Render(fmt.Sprintf("[Resets: %s %s]",
		resetTime.Local().Format("Mon"),
		resetTime.Local().Format("3:04 PM")))
}

// renderWeeklyUsageFromOAuth renders weekly usage from OAuth data (matching JSONL style).
// One row is emitted per model-scoped weekly limit the API reports, so a limit on a
// model CCU has never heard of still gets a bar.
func renderWeeklyUsageFromOAuth(oauthData *oauth.UsageData, limits models.Limits, barWidth int) []string {
	plan := strings.ToLower(limits.PlanName)

	// Combined "All models" weekly limit (always present in API response)
	allModelsReset := weeklyResetSuffix(oauthData.SevenDay.ResetsAt)
	lines := []string{weeklyUsageRow("Weekly - All Models:", oauthData.SevenDay.Utilisation,
		allModelsReset, barWidth)}

	for _, limit := range oauthData.WeeklyModelLimits() {
		label := fmt.Sprintf("Weekly - %s:", GetModelStyle(limit.ModelName()).Render(limit.Label()))
		suffix := weeklySuffixForModel(plan, limit, allModelsReset)
		lines = append(lines, weeklyUsageRow(label, limit.Percent, suffix, barWidth))
	}

	return lines
}

// weeklySuffixForModel picks the trailing column for a per-model weekly bar.
// When the plan publishes an hour allowance for the model we show hours used;
// otherwise we show the reset time rather than inventing a limit we don't know.
// A reset time identical to the All Models row's is dropped as noise, so the
// column only ever draws attention to a model that resets on its own schedule.
func weeklySuffixForModel(plan string, limit oauth.Limit, allModelsReset string) string {
	if limitHours := models.WeeklyHoursForModel(plan, limit.ModelName()); limitHours > 0 {
		usedHours := (limit.Percent / 100) * limitHours
		return GetPercentageStyle(limit.Percent).Render(
			fmt.Sprintf("(%.1f / %.1f hrs)", usedHours, limitHours))
	}
	if limit.ResetsAt != nil {
		if suffix := weeklyResetSuffix(*limit.ResetsAt); suffix != allModelsReset {
			return suffix
		}
	}
	return ""
}

// renderSessionMetricsFromOAuth renders session metrics from OAuth data (matching JSONL style)
func renderSessionMetricsFromOAuth(oauthData *oauth.UsageData, sessionDistribution string, barWidth int, now time.Time) []string {
	var lines []string

	// Utilisation with the session-rollover staleness clamp applied
	percent, resetTime, stale := oauthData.EffectiveFiveHour(now)
	if stale {
		// Clear distribution since it's also from the old session
		sessionDistribution = ""
	}

	bar := renderBar(percent, barWidth)

	// Use same green-to-red colour for both bar and percentage
	usageStyle := GetPercentageStyle(percent)

	// Session usage with distribution on same line
	line := formatRow(
		"💸",
		"Session - Usage:",
		usageStyle.Render(bar),
		usageStyle.Render(fmt.Sprintf("%.1f%%", percent)),
		sessionDistribution,
	)
	lines = append(lines, line)

	timeUntilReset := time.Until(resetTime)
	totalSessionDuration := 5 * time.Hour
	remaining := timeUntilReset.Hours()
	if remaining < 0 {
		remaining = 0
	}

	// Calculate percentage remaining (starts at 100%, counts down to 0%)
	remainingPercent := (remaining / totalSessionDuration.Hours()) * 100
	if remainingPercent < 0 {
		remainingPercent = 0
	}
	if remainingPercent > 100 {
		remainingPercent = 100
	}

	// Build progress bar that empties from right to left as time runs out
	timeFilled := max(min(int((remainingPercent/100)*float64(barWidth-2)), barWidth-2), 0)
	// Reverse: empty blocks on left, filled blocks on right (drains from right to left)
	timeBar := "[" + strings.Repeat("░", barWidth-2-timeFilled) + strings.Repeat("█", timeFilled) + "]"

	// For time remaining, use gold → green gradient (100% = gold/calm, 0% = green/ready to reset)
	timeStyle := GetTimeRemainingStyle(remainingPercent)

	timeLine := formatRow(
		"⏳",
		"Session - Reset:",
		timeStyle.Render(timeBar),
		timeStyle.Render(fmt.Sprintf("%.1f%%", remainingPercent)),
		timeStyle.Render(fmt.Sprintf("⏳ Remaining: %.1f / %.1f hours", remaining, totalSessionDuration.Hours())),
	)
	lines = append(lines, timeLine)

	return lines
}

// renderPredictionWithOAuth renders prediction combining OAuth reset time with JSONL burn rate
func renderPredictionWithOAuth(oauthData *oauth.UsageData, session *models.SessionBlock, now time.Time, showWeekly bool) (line string, onlyUpdated bool) {
	// Utilisation with the session-rollover staleness clamp applied
	utilisationPercent, resetTime, _ := oauthData.EffectiveFiveHour(now)

	purpleStyle := lipgloss.NewStyle().Foreground(ColorPrediction)
	pinkStyle := lipgloss.NewStyle().Foreground(ColorOpus)

	var costDepletionStr string
	var costStyle lipgloss.Style
	hasCostPrediction := false

	// Predict session depletion from OAuth utilisation rate (session average).
	// This is more accurate than the CLI-derived cost burn rate because it uses
	// the same data source that determines the session limit, avoiding the
	// mismatch between instantaneous CLI burn rate and total (web + CLI) usage.
	if session != nil && session.IsActive {
		if utilisationPercent >= 100 {
			// Already at or over the session limit
			hasCostPrediction = true
			costDepletionStr = "NOW"
			costStyle = lipgloss.NewStyle().Foreground(ColorDanger)
		} else if utilisationPercent > 0 {
			// Derive burn rate from OAuth utilisation over elapsed session time
			sessionStart := resetTime.Add(-5 * time.Hour)
			elapsedMinutes := now.Sub(sessionStart).Minutes()

			if elapsedMinutes >= 1 {
				utilisationRate := utilisationPercent / elapsedMinutes // % per minute
				remainingPercent := 100.0 - utilisationPercent
				minutesToDepletion := remainingPercent / utilisationRate
				costDepletion := now.Add(time.Duration(minutesToDepletion * float64(time.Minute)))

				hasCostPrediction = true
				costDepletionStr = costDepletion.Local().Format("3:04 PM")

				// Colour based on whether depletion is before or after reset
				if costDepletion.Before(resetTime) {
					// Depletion BEFORE reset - we'll hit limit before resetting (BAD)
					timeUntilDepletion := costDepletion.Sub(now)
					if timeUntilDepletion <= 10*time.Minute {
						costStyle = lipgloss.NewStyle().Foreground(ColorDanger)
					} else if timeUntilDepletion <= 30*time.Minute {
						costStyle = lipgloss.NewStyle().Foreground(ColorPrimary)
					} else {
						costStyle = lipgloss.NewStyle().Foreground(ColorWarning)
					}
				} else {
					// Depletion after reset - show if within 1 hour of reset (near miss)
					timeAfterReset := costDepletion.Sub(resetTime)
					if timeAfterReset <= 1*time.Hour {
						hasCostPrediction = true
						costDepletionStr = costDepletion.Local().Format("3:04 PM") + " (after reset)"
						costStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFD700"))
					} else {
						hasCostPrediction = false
					}
				}
			}
		}
	}

	// Build session prediction part - only show when there's an actual depletion prediction
	var sessionPart string
	if hasCostPrediction {
		sessionPart = fmt.Sprintf("[%s]",
			costStyle.Render(fmt.Sprintf("Session limit: %s", costDepletionStr)))
	}

	// Build weekly prediction parts - only show if there's a problem (not OK).
	// All Models first, then any per-model weekly limit (e.g. Fable) on the same
	// terms, so a model cap about to bind surfaces here even when the account-wide
	// weekly bucket looks healthy.
	var weeklyPart string
	if showWeekly {
		weeklyPart = weeklyPredictionPart("Weekly", analysis.PredictWeeklyDepletion(oauthData, now), now)
		for _, limit := range oauthData.WeeklyModelLimits() {
			label := "Weekly " + limit.Label()
			weeklyPart += weeklyPredictionPart(label, analysis.PredictModelWeeklyDepletion(limit, now), now)
		}
	}

	// Check for unused utilisation warning
	reminder := ""
	timeUntilReset := resetTime.Sub(now)
	if timeUntilReset > 0 && timeUntilReset < time.Hour && utilisationPercent < 75 {
		reminder = " | " + pinkStyle.Render("🛫 Unused session utilisation expiring soon")
	}

	// Build "Updated:" timestamp
	updatedStr := ""
	if !oauthData.FetchedAt.IsZero() {
		dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#666666"))
		updatedStr = " | " + dimStyle.Render(fmt.Sprintf("Updated: %s", oauthData.FetchedAt.Local().Format("3:04 PM")))
	}

	// Only show prediction line if there's an actual prediction or reminder
	hasPrediction := sessionPart != "" || weeklyPart != ""
	if !hasPrediction && reminder == "" {
		if updatedStr != "" {
			// Strip leading " | " from updatedStr when it's the only content
			return "🔮 " + updatedStr[3:], true
		}
		return "", true
	}

	var parts strings.Builder
	parts.WriteString("🔮 ")
	parts.WriteString(purpleStyle.Render("Prediction:"))
	parts.WriteString(" ")
	parts.WriteString(sessionPart)
	parts.WriteString(weeklyPart)
	parts.WriteString(reminder)
	parts.WriteString(updatedStr)
	return parts.String(), false
}

// weeklyPredictionPart formats one weekly limit's prediction as a " | [...]"
// segment for the prediction line. It returns "" when there is nothing to warn
// about: no computable prediction, or depletion comfortably after the reset.
// Labels read as "Weekly limit" and "Weekly Fable limit".
func weeklyPredictionPart(label string, prediction analysis.WeeklyPrediction, now time.Time) string {
	if prediction.ResetTime.IsZero() {
		return ""
	}

	var text string
	var style lipgloss.Style

	switch {
	case prediction.Utilisation >= 100:
		text = label + " limit exceeded!"
		style = lipgloss.NewStyle().Foreground(ColorDanger)

	case prediction.DepletionTime.IsZero():
		return ""

	default:
		depLocal := prediction.DepletionTime.Local()
		depDay := depLocal.Day()
		depletionStr := fmt.Sprintf("%s %d%s %s",
			depLocal.Format("Mon"), depDay, dayOrdinalSuffix(depDay),
			depLocal.Format("3:04 PM"))

		if prediction.WillHitLimit {
			// Will hit limit before weekly reset
			timeUntil := prediction.DepletionTime.Sub(now)
			switch {
			case timeUntil <= 6*time.Hour:
				style = lipgloss.NewStyle().Foreground(ColorDanger) // Red
			case timeUntil <= 12*time.Hour:
				style = lipgloss.NewStyle().Foreground(ColorPrimary) // Orange
			default:
				style = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFD700"))
			}
			text = fmt.Sprintf("%s limit: %s", label, depletionStr)
		} else {
			// Depletion after weekly reset - show only if within 1 day of reset
			if prediction.DepletionTime.Sub(prediction.ResetTime) > 24*time.Hour {
				return ""
			}
			style = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFD700"))
			text = fmt.Sprintf("%s limit: %s (after reset)", label, depletionStr)
		}
	}

	return " | [" + style.Render(text) + "]"
}

// renderCacheHitRateLine renders a cache hit rate row, styled to match other dashboard rows.
// Cache hit rate is "good when high", so the colour gradient is inverted: 100% → green, 0% → red.
func renderCacheHitRateLine(label string, rate float64, barWidth int, suffix string) string {
	// Cache hit thresholds: >=93% green, >=90% yellow, >=85% orange, <85% red
	style := GetCacheHitRateStyle(rate)

	return formatRow(
		"🔁",
		label,
		style.Render(renderBar(rate, barWidth)),
		style.Render(fmt.Sprintf("%.1f%%", rate)),
		suffix,
	)
}

// renderSessionCacheHitRate computes and renders cache hit rate for the current session.
// Returns empty string when there is no input activity (rate of 0% with no data is misleading).
func renderSessionCacheHitRate(session *models.SessionBlock, rowLabel string, barWidth int, advanced bool) string {
	if session == nil || session.IsGap {
		return ""
	}
	var input, cacheCreate, cacheRead int
	for _, stats := range session.PerModelStats {
		input += stats.InputTokens
		cacheCreate += stats.CacheCreationTokens
		cacheRead += stats.CacheReadTokens
	}
	if input+cacheCreate+cacheRead == 0 {
		return ""
	}
	rate := analysis.CalculateCacheHitRate(input, cacheCreate, cacheRead)
	return renderCacheHitRateLine(rowLabel+" - Cache Hit:", rate, barWidth, sessionCache1hString(session, advanced))
}

// weeklyCacheHitWarnThreshold is the rate below which the weekly cache hit row is shown.
// At or above this threshold, caching is healthy and the row is hidden to reduce noise.
const weeklyCacheHitWarnThreshold = 90.0

// renderWeeklyCacheHitRate computes and renders cache hit rate for the last 7 days.
// Returns empty string when there is no input activity in the window or when the rate
// is at/above weeklyCacheHitWarnThreshold (only surface the metric when it needs attention).
func renderWeeklyCacheHitRate(blocks []models.SessionBlock, now time.Time, barWidth int) string {
	cutoff := now.Add(-7 * 24 * time.Hour)
	var input, cacheCreate, cacheRead int
	for _, b := range blocks {
		if b.IsGap || b.StartTime.Before(cutoff) {
			continue
		}
		for _, stats := range b.PerModelStats {
			input += stats.InputTokens
			cacheCreate += stats.CacheCreationTokens
			cacheRead += stats.CacheReadTokens
		}
	}
	if input+cacheCreate+cacheRead == 0 {
		return ""
	}
	rate := analysis.CalculateCacheHitRate(input, cacheCreate, cacheRead)
	if rate >= weeklyCacheHitWarnThreshold {
		return ""
	}
	return renderCacheHitRateLine("Weekly - Cache Hit:", rate, barWidth, "")
}

// renderOAuthLimitWarning renders warning if OAuth limits are approaching
func renderOAuthLimitWarning(oauthData *oauth.UsageData, now time.Time) string {
	// If the session just rolled over, high utilisation is likely stale - don't warn
	percent, _, stale := oauthData.EffectiveFiveHour(now)
	if stale {
		return ""
	}

	if percent > 95 {
		warningText := fmt.Sprintf("🚨 CRITICAL: Session usage at %.1f%%!", percent)
		return CriticalStyle.Render(warningText)
	} else if percent > 85 {
		warningText := fmt.Sprintf("❗ WARNING: Session usage at %.1f%%", percent)
		return WarningStyle.Render(warningText)
	}

	return ""
}
