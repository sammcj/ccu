package ui

import (
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sammcj/ccu/internal/analysis"
	"github.com/sammcj/ccu/internal/models"
	"github.com/sammcj/ccu/internal/oauth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// textAt returns the plain text of line from the 1-based display column col.
func textAt(line string, col int) string {
	return ansi.TruncateLeft(ansi.Strip(line), col-1, "")
}

func TestFormatRowColumns(t *testing.T) {
	row := formatRow("💸", "Session - Usage:", "[bar]", "9.0%", "[Opus 5: 92.5%]")

	assert.NotContains(t, row, "\x1b[", "the cell renderer drops cursor movement, so rows must be plain padding")
	assert.True(t, strings.HasPrefix(textAt(row, colPosLabel), "Session - Usage:"))
	assert.True(t, strings.HasPrefix(textAt(row, colPosBar), "[bar]"))
	assert.True(t, strings.HasPrefix(textAt(row, colPosValue), "9.0%"))
	assert.Equal(t, "[Opus 5: 92.5%]", textAt(row, colPosSuffix))

	t.Run("styled columns align by printable width", func(t *testing.T) {
		styled := formatRow("🔥", "Burn:", lipgloss.NewStyle().Foreground(ColorDanger).Render("[bar]"), "1/min", "")
		assert.True(t, strings.HasPrefix(textAt(styled, colPosValue), "1/min"))
	})

	t.Run("overlong label keeps a gap", func(t *testing.T) {
		long := formatRow("💸", strings.Repeat("x", 30), "[bar]", "1", "")
		assert.Contains(t, ansi.Strip(long), strings.Repeat("x", 30)+" [bar]")
	})
}

// Dashboard emoji must not carry a variation selector: the cell renderer
// counts those as 1 cell where the terminal draws 2, which shifts the row.
// Scans the package source so rarely rendered rows are covered too.
func TestDashboardEmojiHaveNoVariationSelector(t *testing.T) {
	variationSelector := string(rune(0xFE0F))
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		require.NoError(t, err)
		assert.NotContains(t, string(src), variationSelector, name)
	}
}

func TestClipRow(t *testing.T) {
	row := formatRow("💸", "Session - Usage:", "[bar]", "9.0%", "[Opus 5: 92.5%, Fable 5.1: 7.2%, Sonnet 5: 0.3%]")

	t.Run("width 0 leaves the line alone", func(t *testing.T) {
		assert.Equal(t, row, clipRow(row, 0))
	})

	t.Run("long rows clipped by printable width", func(t *testing.T) {
		width := colPosSuffix - 1 + 20
		got := clipRow(row, width)
		assert.Equal(t, width, ansi.StringWidth(got))
		assert.True(t, strings.HasSuffix(got, "…"))
		assert.Equal(t, ansi.Strip(row)[:colPosSuffix-1], ansi.Strip(got)[:colPosSuffix-1], "columns before the suffix are untouched")
	})

	t.Run("plain lines clipped by printable width", func(t *testing.T) {
		line := "🔮 Prediction: " + strings.Repeat("x", 100)
		got := clipRow(line, 40)
		assert.Equal(t, 40, ansi.StringWidth(got))
	})

	t.Run("short lines are untouched", func(t *testing.T) {
		assert.Equal(t, row, clipRow(row, 200))
	})

	t.Run("each line of a multi-line row is clipped on its own", func(t *testing.T) {
		assert.Equal(t, "abcdef\nghijkl", clipRow("abcdef\nghijkl", 8))
		assert.Equal(t, "abcd…\nghij…", clipRow("abcdef\nghijkl", 5))
	})
}

func TestSessionRowLabels(t *testing.T) {
	limited := &oauth.UsageData{FetchedAt: time.Now(), FiveHour: &oauth.UsageWindow{}}
	unlimited := &oauth.UsageData{FetchedAt: time.Now()}

	tests := []struct {
		name      string
		plan      string
		oauthData *oauth.UsageData
		age       time.Duration
		wantLast  bool
	}{
		{name: "ultra without oauth", plan: "ultra", wantLast: true},
		{name: "ultra with oauth", plan: "ultra", oauthData: unlimited, wantLast: true},
		{name: "max20 alias", plan: "max20", oauthData: unlimited, wantLast: true},
		{name: "api signal beats a default plan", plan: "max5", oauthData: unlimited, wantLast: true},
		{name: "api session limit beats the plan", plan: "ultra", oauthData: limited},
		{name: "ended block is not the last 5 hours", plan: "ultra", oauthData: unlimited, age: 10 * time.Hour},
		{name: "plan with a session limit", plan: "max5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blocks := analysis.CreateSessionBlocks([]models.UsageEntry{{
				Timestamp:       time.Now().UTC().Add(-tt.age),
				Model:           "claude-opus-4-5",
				InputTokens:     10,
				CacheReadTokens: 90,
			}})
			require.Len(t, blocks, 1)

			result := ansi.Strip(RenderDashboard(DashboardData{
				Config:         models.DefaultConfig(),
				Limits:         models.GetLimits(tt.plan),
				CurrentSession: &blocks[0],
				OAuthData:      tt.oauthData,
			}))

			if tt.wantLast {
				assert.Contains(t, result, "Last 5h - Cache Hit:")
				assert.Contains(t, result, "Last 5h:")
				assert.NotContains(t, result, "Session")
				return
			}
			assert.Contains(t, result, "Session - Cache Hit:")
			assert.NotContains(t, result, "Last 5h")
		})
	}
}

func TestBurnRateRowsClipIndependently(t *testing.T) {
	// No session limit means no reset suffix, which is when both rows hit the
	// plain clipping path. 130 columns fits each row but not the two combined.
	result := ansi.Strip(RenderDashboard(DashboardData{
		Config:         models.DefaultConfig(),
		Limits:         models.GetLimits("ultra"),
		CurrentSession: &models.SessionBlock{},
		Width:          130,
	}))

	assert.Contains(t, result, "/min")
	assert.Contains(t, result, "/hr", "cost row keeps its value")
}

func TestSessionActivityUsesRowColumns(t *testing.T) {
	session := &models.SessionBlock{CostUSD: 9.35, MessageCount: 72}

	got := renderSessionActivity(session, "Session", "[Opus 5.5: 100.0%]")

	assert.True(t, strings.HasPrefix(ansi.Strip(got), "💸"))
	assert.True(t, strings.HasPrefix(textAt(got, colPosLabel), "Session:"), "label starts where other rows do")
	assert.Equal(t, "[Opus 5.5: 100.0%]", textAt(got, colPosSuffix))
	assert.Contains(t, ansi.Strip(got), "$9.35 | 72 messages")

	assert.NotContains(t, ansi.Strip(renderSessionActivity(session, "Session", "")), "[", "no distribution, no suffix column")
}

func TestSessionFallbackResetRowUsesRowColumns(t *testing.T) {
	now := time.Now()
	session := &models.SessionBlock{EndTime: now.Add(2 * time.Hour)}

	lines := renderSessionFallback("", session, now, "", true)

	require.GreaterOrEqual(t, len(lines), 2)
	assert.True(t, strings.HasPrefix(ansi.Strip(lines[1]), "⏳"))
	assert.True(t, strings.HasPrefix(textAt(lines[1], colPosLabel), "Time before reset:"))
	assert.Contains(t, ansi.Strip(lines[1]), "2.0 hours remaining")
}

func TestFormatModelNameSimple(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		// Model names with dates
		{"claude-opus-4-5-20251101", "Opus 4.5"},
		{"claude-sonnet-4-20250514", "Sonnet 4"},
		{"claude-haiku-3-5-20241022", "Haiku 3.5"},
		{"claude-sonnet-5-1-20260301", "Sonnet 5.1"},
		{"claude-opus-5-20260101", "Opus 5"},

		// Without dates
		{"claude-opus-4-5", "Opus 4.5"},
		{"claude-sonnet-4", "Sonnet 4"},
		{"opus-4-5", "Opus 4.5"},
		{"sonnet", "Sonnet"},
		{"claude-3-opus", "Opus"},
		{"claude-3-5-sonnet", "Sonnet"},
		{"claude-3-haiku", "Haiku"},

		// Fable / Mythos
		{"claude-fable-5", "Fable 5"},
		{"claude-mythos-5", "Mythos 5"},

		// Simple names
		{"opus", "Opus"},
		{"sonnet", "Sonnet"},
		{"haiku", "Haiku"},

		// Unknown models pass through
		{"unknown-model", "unknown-model"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := FormatModelNameSimple(tt.input)
			assert.Equal(t, tt.expected, result, "Model name formatting mismatch")
		})
	}
}

// TestRenderEstimatedPricingNotice checks the notice appears only when a session
// used a model CCU cannot price exactly. A cost derived from a fallback rate has
// to be labelled as an estimate - the alternative is presenting a guessed number
// with the same confidence as a measured one.
func TestRenderEstimatedPricingNotice(t *testing.T) {
	sessionUsing := func(modelNames ...string) models.SessionBlock {
		stats := make(map[string]*models.ModelStats, len(modelNames))
		for _, name := range modelNames {
			stats[name] = &models.ModelStats{InputTokens: 100, OutputTokens: 50}
		}
		return models.SessionBlock{PerModelStats: stats}
	}

	t.Run("silent when every model is priced", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("claude-opus-5", "claude-sonnet-4-6"),
		})
		assert.Empty(t, notice, "no notice when every rate is published")
	})

	t.Run("silent for fable 5.1", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("claude-fable-5-1"),
		})
		assert.Empty(t, notice, "fable 5.1 has a published rate")
	})

	t.Run("names the unpriced model and the family rate that stood in", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("claude-opus-5", "claude-opus-6"),
		})
		assert.Contains(t, notice, "claude-opus-6")
		assert.Contains(t, notice, "using current Opus family rates")
		assert.NotContains(t, notice, "claude-opus-5", "priced models must not be listed")
	})

	t.Run("future fable versions use fable family rates", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("claude-fable-5-2", "claude-fable-5-3", "claude-fable-6"),
		})
		assert.Contains(t, notice, "claude-fable-5-3 - using current Fable family rates")
		assert.Contains(t, notice, "claude-fable-6 - using current Fable family rates")
		assert.NotContains(t, notice, "claude-fable-5-2 ", "priced models must not be listed")
	})

	t.Run("unrecognised model is flagged as an estimate", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("gpt-4"),
		})
		assert.Contains(t, notice, "gpt-4 - its costs are estimates")
		assert.NotContains(t, notice, "family rates")
	})

	t.Run("deduplicates across sessions", func(t *testing.T) {
		notice := renderEstimatedPricingNotice([]models.SessionBlock{
			sessionUsing("claude-opus-6"),
			sessionUsing("claude-opus-6"),
		})
		assert.Equal(t, 1, strings.Count(notice, "claude-opus-6"))
	})

	t.Run("handles sessions with no model stats", func(t *testing.T) {
		assert.Empty(t, renderEstimatedPricingNotice(nil))
		assert.Empty(t, renderEstimatedPricingNotice([]models.SessionBlock{{}}))
	})
}

// TestResetTimeCalculation tests that reset times in the past are correctly adjusted
func TestResetTimeCalculation(t *testing.T) {
	tests := []struct {
		name            string
		resetTimeStr    string
		currentTime     string
		expectedResetIn time.Duration
	}{
		{
			name:            "Reset time in past - should add 5 hours",
			resetTimeStr:    "2025-12-03T12:00:00Z",
			currentTime:     "2025-12-03T12:57:00Z",
			expectedResetIn: 4*time.Hour + 3*time.Minute, // 5:00 PM - 12:57 PM = 4h 3m
		},
		{
			name:            "Reset time in future - no adjustment needed",
			resetTimeStr:    "2025-12-03T17:00:00Z",
			currentTime:     "2025-12-03T12:57:00Z",
			expectedResetIn: 4*time.Hour + 3*time.Minute,
		},
		{
			name:            "Reset time exactly now - should add 5 hours",
			resetTimeStr:    "2025-12-03T13:00:00Z",
			currentTime:     "2025-12-03T13:00:00Z",
			expectedResetIn: 5 * time.Hour,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetTime, err := time.Parse(time.RFC3339, tt.resetTimeStr)
			assert.NoError(t, err)

			now, err := time.Parse(time.RFC3339, tt.currentTime)
			assert.NoError(t, err)

			// Apply the same logic as renderSessionMetricsFromOAuth
			if !resetTime.After(now) {
				resetTime = resetTime.Add(5 * time.Hour)
			}

			timeUntilReset := resetTime.Sub(now)

			// Allow 1 second tolerance for time calculations
			assert.InDelta(t, tt.expectedResetIn.Seconds(), timeUntilReset.Seconds(), 1.0,
				"Reset time should be %v from now, got %v", tt.expectedResetIn, timeUntilReset)
		})
	}
}

func TestDayOrdinalSuffix(t *testing.T) {
	tests := []struct {
		day      int
		expected string
	}{
		{1, "st"}, {2, "nd"}, {3, "rd"}, {4, "th"},
		{11, "th"}, {12, "th"}, {13, "th"},
		{21, "st"}, {22, "nd"}, {23, "rd"}, {24, "th"},
		{31, "st"},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("day_%d", tt.day), func(t *testing.T) {
			assert.Equal(t, tt.expected, dayOrdinalSuffix(tt.day))
		})
	}
}

func TestPredictionAfterSessionReset(t *testing.T) {
	// When session depletion is within 1 hour after reset, should show "(after reset)"
	now := time.Date(2025, 12, 3, 12, 0, 0, 0, time.UTC)
	resetTime := time.Date(2025, 12, 3, 14, 0, 0, 0, time.UTC) // 2 hours from now

	oauthData := &oauth.UsageData{
		FetchedAt: now,
	}
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = resetTime.Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 60 // 60% used in 3 hours (session started at 9:00)
	oauthData.SevenDay.ResetsAt = time.Date(2025, 12, 7, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	oauthData.SevenDay.Utilisation = 20

	session := &models.SessionBlock{IsActive: true}

	result, _ := renderPredictionWithOAuth(oauthData, session, now, false)

	// Session start: 14:00 - 5h = 09:00. Elapsed: 3h = 180min.
	// Rate: 60%/180min = 0.333%/min. Remaining: 40%.
	// Minutes to depletion: 40/0.333 = 120min = 2h.
	// Depletion: 12:00 + 2h = 14:00, exactly at reset.
	// costDepletion.Before(resetTime) is false, and Sub(resetTime) = 0 <= 1h.
	assert.Contains(t, result, "after reset")
}

func TestPredictionNotShownWhenFarAfterReset(t *testing.T) {
	// When session depletion is more than 1 hour after reset, no session prediction shown
	now := time.Date(2025, 12, 3, 12, 0, 0, 0, time.UTC)
	resetTime := time.Date(2025, 12, 3, 13, 0, 0, 0, time.UTC) // 1 hour from now

	oauthData := &oauth.UsageData{
		FetchedAt: now,
	}
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = resetTime.Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 10 // Low usage, depletion far away
	oauthData.SevenDay.ResetsAt = time.Date(2025, 12, 7, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	oauthData.SevenDay.Utilisation = 5

	session := &models.SessionBlock{IsActive: true}

	result, _ := renderPredictionWithOAuth(oauthData, session, now, false)

	// Low usage rate = depletion far after reset. Should not show session prediction or "after reset".
	assert.NotContains(t, result, "Session limit:")
	assert.NotContains(t, result, "after reset")
}

func TestWeeklyPredictionAfterReset(t *testing.T) {
	// Weekly depletion within 1 day after weekly reset should show "(after reset)"
	// Set now to 6 days into the week with ~85% utilisation so the linear projection
	// lands just after the weekly reset.
	weeklyReset := time.Date(2025, 12, 7, 10, 0, 0, 0, time.UTC)
	weekStart := weeklyReset.Add(-7 * 24 * time.Hour) // Nov 30 10:00 UTC
	now := weekStart.Add(6 * 24 * time.Hour)          // Dec 6 10:00 UTC (6 days in)

	// 85% used in 6 days = ~14.17%/day. Remaining 15% takes ~1.06 days.
	// Depletion: Dec 6 10:00 + ~25.4h = ~Dec 7 11:24 (after Dec 7 10:00 reset).
	// That's ~1.4h after reset, which is <= 24h.
	oauthData := &oauth.UsageData{
		FetchedAt: now,
	}
	sessionReset := now.Add(3 * time.Hour) // Session resets in 3h (doesn't matter for weekly)
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = sessionReset.Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 30
	oauthData.SevenDay.ResetsAt = weeklyReset.Format(time.RFC3339)
	oauthData.SevenDay.Utilisation = 85

	session := &models.SessionBlock{IsActive: true}

	result, _ := renderPredictionWithOAuth(oauthData, session, now, true)

	assert.Contains(t, result, "after reset", "should show weekly near-miss after reset")
	assert.Contains(t, result, "Weekly limit:", "should contain weekly limit label")
}

// A per-model weekly limit (Fable) about to bind gets its own prediction segment
// even when the All Models bucket is healthy.
func TestWeeklyPredictionPerModelLimit(t *testing.T) {
	weeklyReset := time.Date(2025, 12, 7, 10, 0, 0, 0, time.UTC)
	weekStart := weeklyReset.Add(-7 * 24 * time.Hour)
	now := weekStart.Add(5 * 24 * time.Hour) // 5 days in
	resetStr := weeklyReset.Format(time.RFC3339)

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = now.Add(3 * time.Hour).Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 20
	oauthData.SevenDay.ResetsAt = resetStr
	oauthData.SevenDay.Utilisation = 20 // healthy: 4%/day
	oauthData.Limits = []oauth.Limit{
		{Kind: oauth.KindWeeklyAll, Percent: 20, ResetsAt: &resetStr},
		{
			Kind:     oauth.KindWeeklyScoped,
			Percent:  90, // 18%/day, exhausts in ~13h, well before reset
			ResetsAt: &resetStr,
			Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Fable"}},
		},
	}

	session := &models.SessionBlock{IsActive: true}
	result, _ := renderPredictionWithOAuth(oauthData, session, now, true)

	assert.Contains(t, result, "Weekly Fable limit:", "should predict the Fable weekly limit")
	assert.NotContains(t, result, "Weekly limit:", "healthy All Models bucket should stay quiet")
}

// A per-model limit that won't be hit before its reset adds nothing to the line.
func TestWeeklyPredictionPerModelLimitQuietWhenSafe(t *testing.T) {
	weeklyReset := time.Date(2025, 12, 7, 10, 0, 0, 0, time.UTC)
	weekStart := weeklyReset.Add(-7 * 24 * time.Hour)
	now := weekStart.Add(5 * 24 * time.Hour)
	resetStr := weeklyReset.Format(time.RFC3339)

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = now.Add(3 * time.Hour).Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 20
	oauthData.SevenDay.ResetsAt = resetStr
	oauthData.SevenDay.Utilisation = 20
	oauthData.Limits = []oauth.Limit{
		{
			Kind:     oauth.KindWeeklyScoped,
			Percent:  30,
			ResetsAt: &resetStr,
			Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Fable"}},
		},
	}

	result, _ := renderPredictionWithOAuth(oauthData, &models.SessionBlock{IsActive: true}, now, true)

	assert.NotContains(t, result, "Fable", "safe per-model limit should not appear")
}

func TestWeeklyPredictionDateFormat(t *testing.T) {
	// Verify weekly prediction uses "Mon 27th" format with ordinal day
	weeklyReset := time.Date(2025, 12, 10, 10, 0, 0, 0, time.UTC)
	weekStart := weeklyReset.Add(-7 * 24 * time.Hour)
	now := weekStart.Add(5 * 24 * time.Hour) // 5 days in

	// 90% used in 5 days = depletion well before reset
	oauthData := &oauth.UsageData{
		FetchedAt: now,
	}
	sessionReset := now.Add(3 * time.Hour)
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = sessionReset.Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 20
	oauthData.SevenDay.ResetsAt = weeklyReset.Format(time.RFC3339)
	oauthData.SevenDay.Utilisation = 90

	session := &models.SessionBlock{IsActive: true}

	result, _ := renderPredictionWithOAuth(oauthData, session, now, true)

	// Should contain ordinal day format (e.g. "8th" or "9th" depending on exact calculation)
	assert.Contains(t, result, "Weekly limit:", "should contain weekly limit label")
	// The depletion date should have an ordinal suffix
	assert.Regexp(t, `\d{1,2}(st|nd|rd|th)`, result, "should contain ordinal day suffix")
}

func TestGetSessionDistributionString(t *testing.T) {
	base := time.Date(2025, 12, 3, 12, 30, 0, 0, time.UTC)

	entries := []models.UsageEntry{
		{Timestamp: base, Model: "claude-opus-4-5-20251101", CostUSD: 2.0, InputTokens: 100, OutputTokens: 50},
		{Timestamp: base.Add(5 * time.Minute), Model: "claude-sonnet-4-20250514", CostUSD: 0.5, InputTokens: 100, OutputTokens: 50},
		{Timestamp: base.Add(10 * time.Minute), Model: "claude-sonnet-4", CostUSD: 0.5, InputTokens: 100, OutputTokens: 50},
	}
	blocks := analysis.CreateSessionBlocks(entries)
	assert.Len(t, blocks, 1)

	got := getSessionDistributionString(&blocks[0])

	// Cost-ranked descending with normalised, formatted names; both sonnet raw
	// names merge into one share via NormaliseModelName.
	expected := "[" +
		GetModelStyle("claude-opus-4-5").Render("Opus 4.5") + ": 66.7%, " +
		GetModelStyle("claude-sonnet-4").Render("Sonnet 4") + ": 33.3%]"
	assert.Equal(t, expected, got)
}

func TestGetSessionDistributionStringEmpty(t *testing.T) {
	assert.Empty(t, getSessionDistributionString(nil))
	assert.Empty(t, getSessionDistributionString(&models.SessionBlock{}))
}

func TestSessionCache1hString(t *testing.T) {
	base := time.Date(2025, 12, 3, 12, 30, 0, 0, time.UTC)
	entries := []models.UsageEntry{
		{Timestamp: base, Model: "claude-opus-5-5", InputTokens: 1, CacheCreationTokens: 1000, CacheCreation1hTokens: 900,
			CostUSD: 1.0, CostUSD5mCache: 1.1},
		{Timestamp: base.Add(time.Minute), Model: "claude-fable-5-1", InputTokens: 1, CacheCreationTokens: 1000, CacheCreation1hTokens: 800,
			CostUSD: 1.0, CostUSD5mCache: 1.1},
	}
	blocks := analysis.CreateSessionBlocks(entries)
	require.Len(t, blocks, 1)

	got := sessionCache1hString(&blocks[0], true)
	// The 1h cache cost $2.00 against $2.20 with the 5m cache
	assert.Equal(t, "[1H Cache: 85% (-$0.20 of $2.00 vs 5m)]", ansi.Strip(got))
	assert.Contains(t, got, lipgloss.NewStyle().Foreground(ColorMuted).Render("1H Cache"))
	assert.Contains(t, got, cacheEfficiencyStyle(9.1).Render("-$0.20"))

	// Subagent requests are judged on their own as well, since they idle differently
	withAgents := analysis.CreateSessionBlocks(append(entries, models.UsageEntry{
		Timestamp: base.Add(2 * time.Minute), Model: "claude-opus-5-5", CacheCreationTokens: 1000, CacheCreation1hTokens: 1000,
		CostUSD: 1.5, CostUSD5mCache: 1.0, Subagent: true,
	}))
	got = sessionCache1hString(&withAgents[0], true)
	assert.Equal(t, "[1H Cache: 90% (+$0.30 of $3.50 vs 5m; agents +$0.50 of $1.50)]", ansi.Strip(got))
	assert.Contains(t, got, cacheEfficiencyStyle(-50).Render("+$0.50"))
	assert.Equal(t, "[1H Cache: 90%]", ansi.Strip(sessionCache1hString(&withAgents[0], false)),
		"the cost comparison stays hidden until advanced view is on")

	worse := analysis.CreateSessionBlocks([]models.UsageEntry{
		{Timestamp: base, Model: "claude-opus-5-5", CacheCreationTokens: 1000, CacheCreation1hTokens: 1000,
			CostUSD: 11.0, CostUSD5mCache: 10.0},
	})
	assert.Equal(t, "[1H Cache: 100% (+$1.00 of $11.00 vs 5m)]", ansi.Strip(sessionCache1hString(&worse[0], true)),
		"the 1h cache cost $1.00 more than the 5m cache")

	unpriced := analysis.CreateSessionBlocks([]models.UsageEntry{
		{Timestamp: base, Model: "claude-opus-5-5", CacheCreationTokens: 1000, CacheCreation1hTokens: 1000},
	})
	assert.Equal(t, "[1H Cache: 100%]", ansi.Strip(sessionCache1hString(&unpriced[0], true)), "no 5m comparison, no efficiency")

	assert.Empty(t, sessionCache1hString(nil, true))
	noWrites := analysis.CreateSessionBlocks([]models.UsageEntry{{Timestamp: base, Model: "claude-opus-5-5", InputTokens: 10}})
	assert.Empty(t, sessionCache1hString(&noWrites[0], true), "no cache writes means no share to show")
}

func TestCacheEfficiencyStyle(t *testing.T) {
	tests := []struct {
		percent float64
		want    color.Color
	}{
		{9.1, ColorSuccess},
		{0, ColorSuccess},
		{-0.1, ColorPercent60},
		{-4.9, ColorPercent60},
		{-5, ColorPercent70},
		{-30, ColorPercent70},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, cacheEfficiencyStyle(tt.percent).GetForeground(), "%.1f%%", tt.percent)
	}
}

func TestRenderSessionCacheHitRate(t *testing.T) {
	base := time.Date(2025, 12, 3, 12, 30, 0, 0, time.UTC)
	const barWidth = 45

	entries := []models.UsageEntry{
		{Timestamp: base, Model: "claude-opus-4-5", InputTokens: 60, CacheCreationTokens: 200, CacheCreation1hTokens: 200, CacheReadTokens: 400, CostUSD: 1.0},
		{Timestamp: base.Add(5 * time.Minute), Model: "claude-sonnet-4", InputTokens: 40, CacheCreationTokens: 100, CacheReadTokens: 200, CostUSD: 0.5},
	}
	blocks := analysis.CreateSessionBlocks(entries)
	assert.Len(t, blocks, 1)

	got := renderSessionCacheHitRate(&blocks[0], "Session", barWidth, true)

	// Token classes summed by hand from the entries above: the per-model
	// aggregates must produce the same rendered line the entry loop did.
	rate := analysis.CalculateCacheHitRate(100, 300, 600)
	expected := renderCacheHitRateLine("Session - Cache Hit:", rate, barWidth, sessionCache1hString(&blocks[0], true))
	assert.Equal(t, expected, got)
	assert.Contains(t, got, "60.0%")
	assert.Contains(t, ansi.Strip(got), "[1H Cache: 67%]", "the 1h cache share sits on the cache hit row")
}

func TestRenderSessionCacheHitRateNoActivity(t *testing.T) {
	// Width is irrelevant with no activity; a narrower bar also exercises the parameter
	const barWidth = 30
	assert.Empty(t, renderSessionCacheHitRate(nil, "Session", barWidth, true))
	assert.Empty(t, renderSessionCacheHitRate(&models.SessionBlock{IsGap: true}, "Session", barWidth, true))
	assert.Empty(t, renderSessionCacheHitRate(&models.SessionBlock{}, "Session", barWidth, true))
}

func TestWeeklySectionShownWithoutPerModelFields(t *testing.T) {
	// The API always returns the combined seven_day field but only includes
	// seven_day_sonnet/seven_day_opus above a usage threshold. The weekly
	// section must still render from the combined field alone.
	now := time.Now().UTC()

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.FiveHour = &oauth.UsageWindow{}
	oauthData.FiveHour.ResetsAt = now.Add(2 * time.Hour).Format(time.RFC3339)
	oauthData.FiveHour.Utilisation = 10
	oauthData.SevenDay.ResetsAt = now.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	oauthData.SevenDay.Utilisation = 5

	result := RenderDashboard(DashboardData{
		Config:         models.DefaultConfig(),
		CurrentSession: &models.SessionBlock{IsActive: true, StartTime: now.Add(-time.Hour), EndTime: now.Add(4 * time.Hour)},
		OAuthData:      oauthData,
	})

	assert.Contains(t, result, "Weekly - All Models:")
	assert.NotContains(t, result, "Weekly - Sonnet:")
	assert.NotContains(t, result, "Weekly - Opus:")
}

// Ultra plans have no 5-hour session limit; the API sends five_hour as null
func TestRenderDashboardWithoutSessionLimit(t *testing.T) {
	now := time.Now().UTC()
	usage := &oauth.UsageData{FetchedAt: now}
	usage.SevenDay.ResetsAt = now.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	usage.SevenDay.Utilisation = 8
	session := &models.SessionBlock{
		IsActive: true, StartTime: now.Add(-time.Hour), EndTime: now.Add(4 * time.Hour),
		CostUSD: 3.5, MessageCount: 12,
	}

	result := ansi.Strip(RenderDashboard(DashboardData{
		Config:         models.DefaultConfig(),
		Limits:         models.GetLimits("ultra"),
		CurrentSession: session,
		OAuthData:      usage,
	}))
	assert.Contains(t, result, "Weekly - All Models:")
	assert.Contains(t, result, "$3.50", "session activity still shows")
	assert.Contains(t, result, "12 messages")
	assert.NotContains(t, result, "Session - Usage:")
	assert.NotContains(t, result, "Session - Reset:")
	assert.NotContains(t, result, "Time before reset")
	for line := range strings.SplitSeq(result, "\n") {
		if strings.Contains(line, "Burn Rate") {
			assert.NotContains(t, line, "Resets:", "no session reset on the burn rate row")
		}
	}

	// JSONL fallback on the same plan must not invent a session reset either
	fallback := ansi.Strip(RenderDashboard(DashboardData{
		Config:         models.DefaultConfig(),
		Limits:         models.GetLimits("ultra"),
		CurrentSession: session,
	}))
	assert.Contains(t, fallback, "$3.50")
	assert.NotContains(t, fallback, "Time before reset")
	assert.NotContains(t, fallback, "Resets:")
}

func TestUsageSourceNoteRendersWithPlanUsage(t *testing.T) {
	now := time.Now().UTC()
	usage := &oauth.UsageData{FetchedAt: now}
	usage.FiveHour = &oauth.UsageWindow{}
	usage.FiveHour.ResetsAt = now.Add(2 * time.Hour).Format(time.RFC3339)
	usage.FiveHour.Utilisation = 10
	usage.SevenDay.ResetsAt = now.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	session := &models.SessionBlock{IsActive: true, StartTime: now.Add(-time.Hour), EndTime: now.Add(4 * time.Hour)}

	result := ansi.Strip(RenderDashboard(DashboardData{
		Config:          models.DefaultConfig(),
		CurrentSession:  session,
		OAuthData:       usage,
		UsageSourceNote: "from Claude Code status line, updated 3m ago",
	}))
	assert.Contains(t, result, "(from Claude Code status line, updated 3m ago)")
	assert.NotContains(t, result, "OAuth unavailable", "plan usage replaces the fallback notice")

	live := ansi.Strip(RenderDashboard(DashboardData{Config: models.DefaultConfig(), CurrentSession: session, OAuthData: usage}))
	assert.NotContains(t, live, "status line")
}

// A terminal too short for the dashboard drops the "updated" lines before any
// usage row, and never the top rows.
func TestRenderDashboardFitsHeight(t *testing.T) {
	now := time.Now().UTC()
	usage := &oauth.UsageData{FetchedAt: now}
	usage.FiveHour = &oauth.UsageWindow{}
	usage.FiveHour.ResetsAt = now.Add(2 * time.Hour).Format(time.RFC3339)
	usage.FiveHour.Utilisation = 10
	usage.SevenDay.ResetsAt = now.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	usage.SevenDay.Utilisation = 8
	session := &models.SessionBlock{IsActive: true, StartTime: now.Add(-time.Hour), EndTime: now.Add(4 * time.Hour)}

	render := func(height int, note string) []string {
		out := ansi.Strip(RenderDashboard(DashboardData{
			Config:          models.DefaultConfig(),
			CurrentSession:  session,
			OAuthData:       usage,
			UsageSourceNote: note,
			Height:          height,
		}))
		return strings.Split(out, "\n")
	}

	for _, note := range []string{"", "from Claude Code status line, updated 3m ago"} {
		full := render(0, note)
		require.Contains(t, strings.ToLower(strings.Join(full, "\n")), "updated", "fixture must show an updated line")

		short := render(len(full)-1, note)
		assert.Len(t, short, len(full)-1)
		assert.Equal(t, full[:len(full)-1], short, "only the bottom updated row goes")

		// Every optional row gone: the usage rows still all show
		shorter := render(len(full)-3, note)
		assert.Equal(t, full[0], shorter[0], "top row kept")
		assert.NotContains(t, strings.ToLower(strings.Join(shorter, "\n")), "updated")
		assert.Contains(t, strings.Join(shorter, "\n"), "Session - Reset:")

		assert.Equal(t, full, render(len(full), note), "no change when it fits")
	}
}

func TestRenderWeeklyUsageFromOAuth_ScopedLimits(t *testing.T) {
	now := time.Now().UTC()
	resetsAt := now.Add(4 * 24 * time.Hour).Format(time.RFC3339)

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.SevenDay.ResetsAt = resetsAt
	oauthData.SevenDay.Utilisation = 49
	oauthData.Limits = []oauth.Limit{
		{Kind: oauth.KindWeeklyAll, Percent: 49},
		{
			Kind:     oauth.KindWeeklyScoped,
			Percent:  45,
			ResetsAt: &resetsAt,
			Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Fable"}},
		},
		{
			Kind:     oauth.KindWeeklyScoped,
			Percent:  25,
			ResetsAt: &resetsAt,
			Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Sonnet"}},
		},
	}

	limits := models.Limits{PlanName: "max5"}
	lines := renderWeeklyUsageFromOAuth(oauthData, limits, 45)

	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "Weekly - All Models:")

	// Sorted by model name, so Fable precedes Sonnet
	assert.Contains(t, lines[1], "Fable")
	assert.Contains(t, lines[1], "45.0%")
	// Fable has no published hour allowance, and its reset matches All Models,
	// so the trailing column is dropped rather than repeating the same time
	assert.NotContains(t, lines[1], "[Resets:")
	assert.NotContains(t, lines[1], "hrs")

	assert.Contains(t, lines[2], "Sonnet")
	assert.Contains(t, lines[2], "(52.5 / 210.0 hrs)")
}

// A model that resets on its own schedule still shows its reset time.
func TestRenderWeeklyUsageFromOAuth_DistinctResetTimeIsShown(t *testing.T) {
	now := time.Now().UTC()
	allReset := now.Add(4 * 24 * time.Hour).Format(time.RFC3339)
	fableReset := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.SevenDay.ResetsAt = allReset
	oauthData.SevenDay.Utilisation = 49
	oauthData.Limits = []oauth.Limit{{
		Kind:     oauth.KindWeeklyScoped,
		Percent:  45,
		ResetsAt: &fableReset,
		Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Fable"}},
	}}

	lines := renderWeeklyUsageFromOAuth(oauthData, models.Limits{PlanName: "max5"}, 45)

	require.Len(t, lines, 2)
	assert.Contains(t, lines[1], "[Resets:")
}

// Sub-second differences in resets_at must not defeat the redundancy check,
// since the rendered time only has minute granularity.
func TestRenderWeeklyUsageFromOAuth_SubSecondResetDriftIsTreatedAsSame(t *testing.T) {
	now := time.Now().UTC().Add(4 * 24 * time.Hour).Truncate(time.Hour)
	allReset := now.Format("2006-01-02T15:04:05.000000Z07:00")
	fableReset := now.Add(337 * time.Microsecond).Format("2006-01-02T15:04:05.000000Z07:00")
	require.NotEqual(t, allReset, fableReset)

	oauthData := &oauth.UsageData{FetchedAt: time.Now().UTC()}
	oauthData.SevenDay.ResetsAt = allReset
	oauthData.Limits = []oauth.Limit{{
		Kind:     oauth.KindWeeklyScoped,
		Percent:  45,
		ResetsAt: &fableReset,
		Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Fable"}},
	}}

	lines := renderWeeklyUsageFromOAuth(oauthData, models.Limits{PlanName: "max5"}, 45)

	require.Len(t, lines, 2)
	assert.NotContains(t, lines[1], "[Resets:")
}

func TestRenderWeeklyUsageFromOAuth_UnknownModelStillRenders(t *testing.T) {
	now := time.Now().UTC()
	resetsAt := now.Add(4 * 24 * time.Hour).Format(time.RFC3339)

	oauthData := &oauth.UsageData{FetchedAt: now}
	oauthData.SevenDay.ResetsAt = resetsAt
	oauthData.Limits = []oauth.Limit{{
		Kind:     oauth.KindWeeklyScoped,
		Percent:  12,
		ResetsAt: &resetsAt,
		Scope:    &oauth.LimitScope{Model: &oauth.LimitModel{DisplayName: "Nimbus"}},
	}}

	const barWidth = 30
	lines := renderWeeklyUsageFromOAuth(oauthData, models.Limits{PlanName: "max5"}, barWidth)

	require.Len(t, lines, 2)
	assert.Contains(t, lines[1], "Nimbus")
	assert.Contains(t, lines[1], "12.0%")

	// The bar honours the requested width: barWidth-2 cells between the brackets
	cells := strings.Count(lines[1], "█") + strings.Count(lines[1], "░")
	assert.Equal(t, barWidth-2, cells)
}

func TestRenderWeeklyCacheHitRate(t *testing.T) {
	now := time.Date(2025, 12, 3, 12, 0, 0, 0, time.UTC)
	const barWidth = 45

	entries := []models.UsageEntry{
		// Older than 7 days - excluded (its cache reads would drag the rate up)
		{Timestamp: now.Add(-8 * 24 * time.Hour), Model: "claude-sonnet-4", InputTokens: 10, CacheReadTokens: 10000, CostUSD: 0.1},
		// Within the window
		{Timestamp: now.Add(-2 * time.Hour), Model: "claude-opus-4-5", InputTokens: 150, CacheCreationTokens: 250, CacheReadTokens: 300, CostUSD: 1.0},
		{Timestamp: now.Add(-1 * time.Hour), Model: "claude-sonnet-4", InputTokens: 50, CacheCreationTokens: 50, CacheReadTokens: 200, CostUSD: 0.5},
	}
	blocks := analysis.CreateSessionBlocks(entries)

	got := renderWeeklyCacheHitRate(blocks, now, barWidth)

	// Only the recent block counts: 500 cache reads / 1000 total = 50%.
	rate := analysis.CalculateCacheHitRate(200, 300, 500)
	expected := renderCacheHitRateLine("Weekly - Cache Hit:", rate, barWidth, "")
	assert.Equal(t, expected, got)
	assert.Contains(t, got, "50.0%")
}

func TestRenderWeeklyCacheHitRateHiddenWhenHealthy(t *testing.T) {
	now := time.Date(2025, 12, 3, 12, 0, 0, 0, time.UTC)
	entries := []models.UsageEntry{
		{Timestamp: now.Add(-1 * time.Hour), Model: "claude-sonnet-4", InputTokens: 50, CacheReadTokens: 950, CostUSD: 0.5},
	}
	blocks := analysis.CreateSessionBlocks(entries)
	assert.Empty(t, renderWeeklyCacheHitRate(blocks, now, 45))
}
