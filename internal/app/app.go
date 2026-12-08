package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/sammcj/ccu/internal/analysis"
	"github.com/sammcj/ccu/internal/api"
	"github.com/sammcj/ccu/internal/data"
	"github.com/sammcj/ccu/internal/models"
	"github.com/sammcj/ccu/internal/oauth"
	"github.com/sammcj/ccu/internal/statusline"
	"github.com/sammcj/ccu/internal/ui"
)

func init() {
	// Bubbletea runs in the alternate screen, so anything written to stderr
	// (the default log destination) corrupts the TUI. Redirect logs to a file
	// under the user's cache dir, or discard them if that isn't writable.
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		log.SetOutput(io.Discard)
		return
	}
	logDir := filepath.Join(cacheDir, "ccu")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		log.SetOutput(io.Discard)
		return
	}
	logPath := filepath.Join(logDir, "ccu.log")
	// Rotate oversized logs (append-only otherwise grows unbounded); rename
	// replaces any previous .old file
	if info, err := os.Stat(logPath); err == nil && info.Size() > maxLogSize {
		_ = os.Rename(logPath, logPath+".old")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.SetOutput(io.Discard)
		return
	}
	log.SetOutput(f)
}

// maxLogSize caps ccu.log; beyond this the file is rotated to ccu.log.old on startup
const maxLogSize = 10 * 1024 * 1024

// Minimum intervals between OAuth API calls to avoid rate limiting (429s).
const (
	oauthNormalInterval = 4 * time.Minute  // Regular polling interval
	oauthForceInterval  = 60 * time.Second // Minimum interval even for urgent refreshes (wake/focus/stale)
)

// Messages
type tickMsg struct {
	time       time.Time
	generation uint64 // Tick chain generation - stale generations are ignored
}
type resumeMsg struct{} // Sent when process resumes from suspension (SIGCONT)
type dataLoadedMsg struct {
	entries            []models.UsageEntry
	oauthData          *oauth.UsageData
	err                error
	oauthErr           error         // Separate OAuth error for proper handling
	oauthDisabled      bool          // Whether OAuth should be permanently disabled
	oauthUserAction    bool          // Whether the OAuth error needs re-authentication (never auto-retry)
	oauthFreshData     bool          // Whether OAuth data was freshly fetched (not from cache)
	oauthRateLimitWait time.Duration // How long to wait before retrying after 429
	statuslineData     *oauth.UsageData
	generation         uint64 // Load generation at dispatch - stale results are dropped
}

// Init initialises the application
func (m AppModel) Init() tea.Cmd {
	return tea.Batch(
		m.spinner.Tick,
		loadDataCmd(m.config),
		tickCmd(m.config.RefreshRate, m.tickGeneration),
	)
}

// Update handles messages and updates the model
func (m AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.KeyPressMsg:
		switch msg.String() {
		case "ctrl+c", "q", "super+d":
			// super is Cmd on macOS. Only kitty keyboard protocol terminals
			// report it, and only when Cmd+D isn't bound in the terminal.
			return m, tea.Quit
		case "a":
			m.showAdvanced = !m.showAdvanced
			return m, nil
		case "space", "r":
			// Manual refresh with rate limiting
			allowed, waitDuration := m.CheckManualRefreshRateLimit()
			if !allowed {
				m.SetRateLimitWarning(
					fmt.Sprintf("Rate limited manual refresh - %.0fs", waitDuration.Seconds()),
					2*time.Second,
				)
				return m, nil
			}
			m.RecordManualRefresh()
			m.SetForceRefresh(true)
			return m, loadDataCmdWithModel(m.config, &m)
		}

	case tea.WindowSizeMsg:
		// The renderer clears and repaints on resize itself
		m.SetDimensions(msg.Width, msg.Height)
		return m, nil

	case tea.FocusMsg:
		// Terminal regained focus - likely user returned after sleep/switching apps
		// Increment tick generation to kill any stale tick chains, then start a fresh one
		m.tickGeneration++
		m.SetForceRefresh(true)
		return m, tea.Batch(
			loadDataCmdWithModel(m.config, &m),
			tickCmd(m.config.RefreshRate, m.tickGeneration),
		)

	case resumeMsg:
		// Process resumed from suspension (SIGCONT) - likely woke from sleep
		// Increment tick generation to kill any stale tick chains, then start a fresh one
		m.tickGeneration++
		m.SetForceRefresh(true)
		return m, tea.Batch(
			loadDataCmdWithModel(m.config, &m),
			tickCmd(m.config.RefreshRate, m.tickGeneration),
		)

	case tickMsg:
		// Ignore ticks from stale generations (old chains that survived sleep/resume)
		if msg.generation != m.tickGeneration {
			return m, nil
		}

		now := msg.time
		// Detect wall clock jump (system wake from sleep)
		// If more time has passed than expected (2x refresh rate), force a fresh fetch
		if !m.lastTickTime.IsZero() {
			elapsed := now.Sub(m.lastTickTime)
			expectedMax := m.config.RefreshRate * 2
			if elapsed > expectedMax {
				// Significant time jump detected - likely woke from sleep
				m.SetForceRefresh(true)
			}
		}
		m.SetLastTickTime(now)

		// Refresh data periodically (with OAuth caching)
		return m, tea.Batch(
			loadDataCmdWithModel(m.config, &m),
			tickCmd(m.config.RefreshRate, m.tickGeneration),
		)

	case dataLoadedMsg:
		// Drop results from superseded loads so a slow load finishing late
		// can't overwrite fresher state
		if msg.generation != m.loadGeneration {
			return m, nil
		}

		// OAuth results are processed before the JSONL error check so a
		// transient JSONL failure doesn't discard OAuth data fetched in the
		// same load.

		// Handle rate limit backoff - don't disable OAuth, just delay next fetch
		if msg.oauthRateLimitWait > 0 {
			m.oauthRateLimitUntil = time.Now().Add(msg.oauthRateLimitWait)
		}

		// Handle OAuth errors - disable OAuth if permanent failure
		if msg.oauthErr != nil && msg.oauthDisabled {
			if !m.HasLoggedOAuthError() {
				log.Printf("OAuth disabled: %v (falling back to JSONL)", msg.oauthErr)
				m.MarkOAuthErrorLogged()
			}
			m.DisableOAuth(msg.oauthErr.Error(), msg.oauthUserAction)
		}

		// Store OAuth data if available
		if msg.oauthData != nil {
			// If OAuth was previously disabled but we got data, it recovered
			if m.IsOAuthDisabled() {
				log.Printf("OAuth recovered successfully")
				m.ReenableOAuth()
			}
			m.SetOAuthData(msg.oauthData)
			// Only update timestamps when we fetched fresh data (not from cache)
			// This ensures the 15-minute weekly refresh check works correctly
			if msg.oauthFreshData {
				now := time.Now()
				m.lastOAuthFetch = now
				m.SetLastWeeklyFetch(now)
			}
		}
		m.statuslineData = msg.statuslineData

		if msg.err != nil {
			m.SetError(msg.err)
			return m, nil
		}

		// Process entries into sessions. On cache hits internal/data returns
		// the identical slice, so the session block structure is unchanged -
		// skip the O(entries) block rebuild and re-run only the time-dependent
		// updates (IsActive/ActualEndTime marking and cost/burn-rate refresh)
		// on the existing blocks.
		now := time.Now()
		sameEntries := len(msg.entries) == len(m.entries) &&
			(len(msg.entries) == 0 || &msg.entries[0] == &m.entries[0])
		var sessions []models.SessionBlock
		if sameEntries {
			sessions = m.sessions
		} else {
			sessions = analysis.CreateSessionBlocks(msg.entries)
		}
		sessions = analysis.MarkActiveSessions(sessions, now)
		sessions = analysis.UpdateSessionCosts(sessions)

		// Update model
		m.SetData(msg.entries, sessions)

		// Push a fresh snapshot to the API server (if running)
		if m.apiServer != nil {
			if snapshot, err := api.BuildStatusResponse(&m, now); err == nil {
				m.apiServer.UpdateSnapshot(snapshot)
			} else {
				log.Printf("api: failed to build snapshot: %v", err)
			}
		}

		return m, nil

	case spinner.TickMsg:
		// Only propagate spinner ticks when loading - otherwise the spinner
		// keeps ticking forever, causing View() to be called every ~100ms
		// which makes time-based displays update unnecessarily frequently
		if m.IsLoading() {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	return m, nil
}

// View renders the application in the alternate screen, with focus reporting
// on so a refocused terminal triggers a refresh.
func (m AppModel) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.ReportFocus = true
	return v
}

func (m AppModel) render() string {
	if m.HasError() {
		return ui.DangerStyle.Render(fmt.Sprintf("Error: %v\n\nPress q to quit", m.GetError()))
	}

	if m.IsLoading() {
		return fmt.Sprintf("\n  %s Loading Claude usage data...\n\n", m.spinner.View())
	}

	if !m.HasData() {
		return ui.WarningStyle.Render("No usage data found.\n\nPress q to quit")
	}

	warning := m.GetRateLimitWarning()
	height := m.height
	if warning != "" && height > 0 {
		height = max(height-1, 1)
	}

	var content string

	// Render based on view mode
	switch m.config.ViewMode {
	case models.ViewModeDaily:
		content = ui.RenderDailyView(m.GetEntries(), m.width)
	case models.ViewModeMonthly:
		content = ui.RenderMonthlyView(m.GetEntries(), m.width)
	default:
		// Create dashboard data
		data := ui.DashboardData{
			Config:                 m.config,
			Limits:                 m.limits,
			CurrentSession:         m.currentSession,
			AllSessions:            m.sessions,
			OAuthData:              m.GetOAuthData(),
			OAuthUnavailableReason: m.getOAuthUnavailableReason(),
			UsageSourceNote:        m.usageSourceNote(time.Now()),
			Width:                  m.width,
			Height:                 height,
			Advanced:               m.showAdvanced,
		}
		content = ui.RenderDashboard(data)
	}

	// Append rate limit warning if active
	if warning != "" {
		content += "\n" + ui.WarningStyle.Render("  "+warning)
	}

	return keepTopRows(content, m.height)
}

// keepTopRows cuts a view taller than the terminal from the bottom. Bubbletea
// keeps the last rows instead, which hides the top of the dashboard.
// Height 0 means unknown.
func keepTopRows(content string, height int) string {
	if height <= 0 {
		return content
	}
	rows := strings.SplitN(content, "\n", height+1)
	if len(rows) <= height {
		return content
	}
	return strings.Join(rows[:height], "\n")
}

// loadDataCmd loads usage data in the background
func loadDataCmd(config *models.Config) tea.Cmd {
	return loadDataCmdWithModel(config, nil)
}

// loadDataCmdWithModel loads data with optional model context for OAuth caching.
//
// All model reads and mutations happen synchronously here, before the returned
// closure runs. The closure captures only value-typed locals. This matters
// because Update uses a value receiver: `model` is a pointer to Update's local
// copy of AppModel. Once Update returns, Bubbletea replaces the live model with
// the returned value; any state the closure writes via `model` would go to the
// discarded copy and be silently lost, and any reads inside the closure would
// see a stale snapshot. Keeping every model touchpoint synchronous means the
// mutations propagate through Update's returned model as the caller expects.
func loadDataCmdWithModel(config *models.Config, model *AppModel) tea.Cmd {
	// Stamp this dispatch with a fresh generation so a slow load finishing
	// after a newer one is dropped (mirrors the tickGeneration pattern).
	// Init dispatches with a nil model; generation 0 matches the zero-valued
	// model until the first stamped dispatch supersedes it.
	var loadGeneration uint64
	if model != nil {
		model.loadGeneration++
		loadGeneration = model.loadGeneration
	}

	forceRefresh := model != nil && model.ShouldForceRefresh()
	if forceRefresh && model != nil {
		model.SetForceRefresh(false) // Clear the flag immediately
	}

	// Check if OAuth should be retried after being disabled
	if model != nil && model.ShouldRetryOAuth() {
		model.ReenableOAuth()
		log.Printf("OAuth re-enabled after cooldown period, retrying")
	}

	oauthNotDisabled := model == nil || !model.IsOAuthDisabled()
	oauthRateLimited := model != nil && !model.oauthRateLimitUntil.IsZero() && time.Now().Before(model.oauthRateLimitUntil)
	weeklyRefreshNeeded := model != nil && !model.GetLastWeeklyFetch().IsZero() && time.Since(model.GetLastWeeklyFetch()) >= 15*time.Minute

	var lastOAuthFetch time.Time
	if model != nil {
		lastOAuthFetch = model.lastOAuthFetch
	}
	timeSinceLastFetch := time.Duration(0)
	if !lastOAuthFetch.IsZero() {
		timeSinceLastFetch = time.Since(lastOAuthFetch)
	}
	pastNormalInterval := model == nil || lastOAuthFetch.IsZero() || timeSinceLastFetch >= oauthNormalInterval
	pastForceInterval := model == nil || lastOAuthFetch.IsZero() || timeSinceLastFetch >= oauthForceInterval

	// isOAuthSessionStale may update model.zeroRemainingStart; call it synchronously
	// so those writes propagate via Update's returned model.
	sessionStale := model != nil && isOAuthSessionStale(model)

	// Gate all OAuth fetches behind minimum intervals to avoid API rate limits (429s).
	// Normal polling: every 4 minutes. Urgent (wake/focus/stale): still respect 60s minimum.
	shouldFetchOAuth := !config.NoOAuth && oauth.IsAvailable() && oauthNotDisabled && !oauthRateLimited &&
		(model == nil ||
			pastNormalInterval ||
			(pastForceInterval && (forceRefresh || sessionStale || weeklyRefreshNeeded)))

	// Snapshot the cached OAuth data and disabled state for the async closure.
	var cachedOAuthData *oauth.UsageData
	var oauthIsDisabled bool
	if model != nil {
		cachedOAuthData = model.oauthData
		oauthIsDisabled = model.IsOAuthDisabled()
	}

	return func() tea.Msg {
		var oauthData *oauth.UsageData
		var oauthErr error
		var oauthShouldDisable bool
		var oauthFreshData bool
		var oauthRateLimitWait time.Duration

		if shouldFetchOAuth {
			client, err := oauth.NewClient()
			if err == nil {
				oauthData, err = client.FetchUsage()
				if err != nil {
					oauthErr = err
					oauthData = nil

					if errors.Is(err, oauth.ErrRateLimited) {
						// Rate limited - use cached data and back off. The API's
						// Retry-After is sometimes shorter than our normal poll
						// interval; in that case respect the normal interval
						// floor to avoid hammering the endpoint and leaving
						// "rate limited" pinned to the UI for minutes at a time.
						apiRetry := oauth.GetRetryAfter(err)
						oauthRateLimitWait = apiRetry
						if cachedOAuthData != nil {
							oauthData = cachedOAuthData
							if oauthRateLimitWait < oauthNormalInterval {
								oauthRateLimitWait = oauthNormalInterval
							}
						} else {
							// No cached data (first load or cache cleared) - use shorter backoff
							// so we retry sooner rather than leaving the UI in fallback mode
							if oauthRateLimitWait > 30*time.Second {
								oauthRateLimitWait = 30 * time.Second
							}
						}
						log.Printf("OAuth rate limited: API asked for %s, backing off %s", apiRetry, oauthRateLimitWait)
					} else if errors.Is(err, oauth.ErrTokenExpired) {
						oauthShouldDisable = true
					} else if !oauth.IsTransientError(err) {
						// Other non-transient errors also disable OAuth
						oauthShouldDisable = true
					}
					// For transient errors (network etc), we'll retry on the next tick
				} else {
					// Successfully fetched fresh OAuth data
					oauthFreshData = true
				}
			} else {
				oauthErr = err
				// Client creation failure is usually permanent (keychain issue)
				oauthShouldDisable = true
			}
		} else if cachedOAuthData != nil && !oauthIsDisabled {
			// Reuse cached OAuth data (oauthFreshData remains false)
			// Don't reuse when OAuth is disabled - the data is stale
			oauthData = cachedOAuthData
		}

		var statuslineData *oauth.UsageData
		if oauthData == nil {
			statuslineData = loadStatuslineData(time.Now())
		}

		// Load at least 7 days (168 hours) of data for weekly usage calculations
		hoursToLoad := config.HoursBack
		if config.ShowWeekly && hoursToLoad < 168 {
			hoursToLoad = 168
		}
		entries, err := data.LoadUsageData(config.DataPath, hoursToLoad)

		return dataLoadedMsg{
			entries:            entries,
			oauthData:          oauthData,
			err:                err,
			oauthErr:           oauthErr,
			oauthDisabled:      oauthShouldDisable,
			oauthUserAction:    oauth.RequiresUserAction(oauthErr),
			oauthFreshData:     oauthFreshData,
			oauthRateLimitWait: oauthRateLimitWait,
			statuslineData:     statuslineData,
			generation:         loadGeneration,
		}
	}
}

// loadStatuslineData reads the rate limits `ccu statusline` captured. A missing
// or empty file is the normal case for anyone who hasn't set it up, or before
// Claude Code next runs the status line after an upgrade.
func loadStatuslineData(now time.Time) *oauth.UsageData {
	path, err := statusline.DefaultPath()
	if err != nil {
		return nil
	}
	usage, err := statusline.Load(path, now)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, statusline.ErrNoUsage) {
			log.Printf("statusline: %v", err)
		}
		return nil
	}
	return usage
}

// ResumeMsg creates a resumeMsg for external callers (e.g. SIGCONT handler)
func ResumeMsg() tea.Msg {
	return resumeMsg{}
}

// tickCmd returns a command that ticks at the given interval with the current generation
func tickCmd(interval time.Duration, generation uint64) tea.Cmd {
	return tea.Tick(interval, func(t time.Time) tea.Msg {
		return tickMsg{time: t, generation: generation}
	})
}

// isOAuthSessionStale checks if the cached OAuth data has a stale session
// This triggers a refresh when:
// 1. The session window has completely ended (reset time + 5 hours is in the past)
// 2. The session just rolled over but utilisation is implausibly high (stale data)
// 3. The remaining time has been at 0 for more than 5 minutes (stuck after sleep)
// 4. More than 2 minutes since last data refresh (handles wake from sleep mid-session)
func isOAuthSessionStale(model *AppModel) bool {
	if model == nil || model.oauthData == nil {
		return false
	}

	now := time.Now()

	// Check if we've been asleep - if last refresh was > 2 minutes ago, force refresh
	// This handles the case where the computer wakes from sleep mid-session
	if !model.lastRefresh.IsZero() && now.Sub(model.lastRefresh) > 2*time.Minute {
		return true
	}

	// Without a session window there is nothing to roll over
	if !model.oauthData.HasSessionLimit() {
		return false
	}

	resetTime, err := oauth.ParseResetTime(model.oauthData.FiveHour.ResetsAt)
	if err != nil {
		return true // Force refresh if we can't parse
	}

	// The API returns the session start time as ResetsAt
	// The actual reset is start time + 5 hours
	actualResetTime := resetTime.Add(5 * time.Hour)

	// If the session window has completely ended, data is stale
	if !actualResetTime.After(now) {
		return true
	}

	// If the session just rolled over but utilisation is implausibly high,
	// the API returned stale utilisation data
	if _, _, stale := model.oauthData.EffectiveFiveHour(now); stale {
		return true
	}

	// Check if remaining time has been at 0 for more than 5 minutes
	// This handles the case where the app wakes from sleep showing stale data
	remaining := time.Until(actualResetTime)
	if remaining <= 0 {
		// Remaining is at 0 - track when this started
		if model.zeroRemainingStart.IsZero() {
			model.SetZeroRemainingStart(now)
		} else if now.Sub(model.zeroRemainingStart) > 5*time.Minute {
			// Been at 0 for over 5 minutes - force refresh
			model.ClearZeroRemainingStart()
			return true
		}
	} else {
		// Remaining time is positive - clear the zero tracking
		model.ClearZeroRemainingStart()
	}

	return false
}
