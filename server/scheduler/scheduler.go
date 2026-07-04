package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron/v3"

	"github.com/eavalenzuela/Moebius/server/metrics"
	"github.com/eavalenzuela/Moebius/server/notify"
	"github.com/eavalenzuela/Moebius/server/store"
	"github.com/eavalenzuela/Moebius/shared/models"
)

// advisoryLockID is the PG advisory lock key for scheduler leader election.
const advisoryLockID int64 = 0x4d6f65626975735f // "Moebius_"

// cronParser uses standard 5-field cron expressions.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Scheduler evaluates scheduled jobs, alert rules, and reaps stuck jobs on a
// tick interval. Runs exactly one instance per cluster via PG advisory lock.
type Scheduler struct {
	pool               *pgxpool.Pool
	store              *store.Store
	notifier           *notify.Notifier
	log                *slog.Logger
	tick               time.Duration
	dispatchedTimeout  time.Duration
	inflightTimeout    time.Duration
	deviceOfflineAfter time.Duration
	alertCooldown      time.Duration

	// lastFired tracks the most recent notification per alert rule for
	// cooldown enforcement. In-memory is sufficient: exactly one scheduler
	// leads at a time, and a leader restart at worst re-sends one alert.
	lastFired map[string]time.Time
}

// Config bundles the knobs for the scheduler.
type Config struct {
	TickSeconds                int
	ReaperDispatchedTimeoutSec int
	ReaperInflightTimeoutSec   int
	DeviceOfflineAfterSec      int
	AlertCooldownSeconds       int
}

// New creates a Scheduler. dispatchedTimeoutSec and inflightTimeoutSec may be
// 0 (or negative) to fall back to conservative defaults.
func New(pool *pgxpool.Pool, st *store.Store, notifier *notify.Notifier, log *slog.Logger, cfg Config) *Scheduler {
	tickSeconds := cfg.TickSeconds
	if tickSeconds <= 0 {
		tickSeconds = 30
	}
	dispatchedTimeoutSec := cfg.ReaperDispatchedTimeoutSec
	if dispatchedTimeoutSec <= 0 {
		dispatchedTimeoutSec = 300
	}
	inflightTimeoutSec := cfg.ReaperInflightTimeoutSec
	if inflightTimeoutSec <= 0 {
		inflightTimeoutSec = 3600
	}
	deviceOfflineAfterSec := cfg.DeviceOfflineAfterSec
	if deviceOfflineAfterSec <= 0 {
		deviceOfflineAfterSec = 300
	}
	alertCooldownSec := cfg.AlertCooldownSeconds
	if alertCooldownSec <= 0 {
		alertCooldownSec = 1800
	}
	return &Scheduler{
		pool:               pool,
		store:              st,
		notifier:           notifier,
		log:                log,
		tick:               time.Duration(tickSeconds) * time.Second,
		dispatchedTimeout:  time.Duration(dispatchedTimeoutSec) * time.Second,
		inflightTimeout:    time.Duration(inflightTimeoutSec) * time.Second,
		deviceOfflineAfter: time.Duration(deviceOfflineAfterSec) * time.Second,
		alertCooldown:      time.Duration(alertCooldownSec) * time.Second,
		lastFired:          make(map[string]time.Time),
	}
}

// Run blocks until ctx is cancelled. It acquires a PG advisory lock for leader
// election — only one scheduler instance runs at a time.
func (s *Scheduler) Run(ctx context.Context) error {
	s.log.Info("scheduler starting, attempting leader election")

	// Try to acquire session-level advisory lock (blocks until acquired or ctx cancelled)
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection for advisory lock: %w", err)
	}
	defer conn.Release()

	// pg_try_advisory_lock returns true if lock acquired; false if another session holds it.
	// We loop with pg_try so we can respect ctx cancellation.
	for {
		var acquired bool
		err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", advisoryLockID).Scan(&acquired)
		if err != nil {
			return fmt.Errorf("advisory lock query: %w", err)
		}
		if acquired {
			s.log.Info("leader lock acquired")
			break
		}
		s.log.Debug("leader lock held by another instance, retrying")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}

	// Release advisory lock on exit
	defer func() {
		// Use background context since ctx may be cancelled
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(releaseCtx, "SELECT pg_advisory_unlock($1)", advisoryLockID)
		s.log.Info("leader lock released")
	}()

	s.log.Info("scheduler running", slog.Duration("tick", s.tick))
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.log.Info("scheduler shutting down")
			return nil
		case <-ticker.C:
			s.runTick(ctx)
		}
	}
}

// RunTickOnce runs a single tick's worth of scheduled-job evaluation, alert
// evaluation, and reaping. It is exported so operators (and integration
// tests) can trigger a tick on demand instead of waiting for the interval.
// Requires the caller to have ensured leader election is handled — normally
// this is used from admin tools or tests that already control the scheduler.
func (s *Scheduler) RunTickOnce(ctx context.Context) {
	s.runTick(ctx)
}

func (s *Scheduler) runTick(ctx context.Context) {
	now := time.Now().UTC()

	// Evaluate due scheduled jobs
	s.evaluateScheduledJobs(ctx, now)

	// Evaluate alert rules
	s.evaluateAlertRules(ctx, now)

	// Reap stuck jobs and expired tokens
	s.reapStuckDispatchedJobs(ctx, now)
	s.reapStuckInflightJobs(ctx, now)
	s.reapExpiredEnrollmentTokens(ctx, now)

	// Mark stale devices offline
	s.markStaleDevicesOffline(ctx, now)
}

// markStaleDevicesOffline transitions devices from online to offline once
// they have not checked in within deviceOfflineAfter. Check-in flips them
// back to online. Revoked/unknown devices are left untouched.
func (s *Scheduler) markStaleDevicesOffline(ctx context.Context, now time.Time) {
	cutoff := now.Add(-s.deviceOfflineAfter)
	tag, err := s.pool.Exec(ctx,
		`UPDATE devices
		   SET status = $1
		 WHERE status = $2 AND last_seen_at < $3`,
		models.DeviceStatusOffline, models.DeviceStatusOnline, cutoff,
	)
	if err != nil {
		s.log.Error("failed to mark stale devices offline", slog.String("error", err.Error()))
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		s.log.Info("marked stale devices offline",
			slog.Int64("count", n),
			slog.Duration("offline_after", s.deviceOfflineAfter),
		)
	}
}

// reapStuckDispatchedJobs requeues jobs that were dispatched to an agent but
// never acknowledged within dispatchedTimeout. This handles agents that went
// offline after the server dispatched a job.
func (s *Scheduler) reapStuckDispatchedJobs(ctx context.Context, now time.Time) {
	cutoff := now.Add(-s.dispatchedTimeout)
	tag, err := s.pool.Exec(ctx,
		`UPDATE jobs
		   SET status = $1, dispatched_at = NULL
		 WHERE status = $2 AND dispatched_at < $3`,
		models.JobStatusQueued, models.JobStatusDispatched, cutoff,
	)
	if err != nil {
		s.log.Error("reaper: failed to requeue stuck dispatched jobs", slog.String("error", err.Error()))
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		s.log.Info("reaper: requeued stuck dispatched jobs",
			slog.Int64("count", n),
			slog.Duration("timeout", s.dispatchedTimeout),
		)
	}
}

// reapStuckInflightJobs terminates jobs that an agent acknowledged (or
// reported as running) but never completed within inflightTimeout. The job is
// moved to timed_out with a synthetic last_error so operators can tell why.
func (s *Scheduler) reapStuckInflightJobs(ctx context.Context, now time.Time) {
	cutoff := now.Add(-s.inflightTimeout)
	tag, err := s.pool.Exec(ctx,
		`UPDATE jobs
		   SET status = $1,
		       completed_at = $2,
		       last_error = $3
		 WHERE status IN ($4, $5)
		   AND COALESCE(started_at, acknowledged_at) < $6`,
		models.JobStatusTimedOut, now,
		"reaper: agent never reported completion within inflight timeout",
		models.JobStatusAcknowledged, models.JobStatusRunning, cutoff,
	)
	if err != nil {
		s.log.Error("reaper: failed to time out in-flight jobs", slog.String("error", err.Error()))
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		s.log.Info("reaper: timed out in-flight jobs",
			slog.Int64("count", n),
			slog.Duration("timeout", s.inflightTimeout),
		)
	}
}

// reapExpiredEnrollmentTokens deletes unused enrollment tokens past their
// expiry. Used tokens are retained for audit trail (used_at is set).
func (s *Scheduler) reapExpiredEnrollmentTokens(ctx context.Context, now time.Time) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM enrollment_tokens
		  WHERE used_at IS NULL AND expires_at < $1`,
		now,
	)
	if err != nil {
		s.log.Error("reaper: failed to delete expired enrollment tokens", slog.String("error", err.Error()))
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		s.log.Info("reaper: deleted expired enrollment tokens",
			slog.Int64("count", n),
		)
	}
}

func (s *Scheduler) evaluateScheduledJobs(ctx context.Context, now time.Time) {
	due, err := s.store.ListDueScheduledJobs(ctx, now)
	if err != nil {
		s.log.Error("failed to list due scheduled jobs", slog.String("error", err.Error()))
		return
	}

	for _, sj := range due {
		s.log.Info("executing scheduled job",
			slog.String("scheduled_job_id", sj.ID),
			slog.String("name", sj.Name),
			slog.String("job_type", sj.JobType),
		)

		if err := s.dispatchScheduledJob(ctx, &sj, now); err != nil {
			s.log.Error("failed to dispatch scheduled job",
				slog.String("scheduled_job_id", sj.ID),
				slog.String("error", err.Error()),
			)
			continue
		}

		// Compute next run
		sched, err := cronParser.Parse(sj.CronExpr)
		if err != nil {
			s.log.Error("invalid cron expression on scheduled job",
				slog.String("scheduled_job_id", sj.ID),
				slog.String("cron_expr", sj.CronExpr),
				slog.String("error", err.Error()),
			)
			continue
		}
		nextRun := sched.Next(now)

		if err := s.store.MarkScheduledJobRun(ctx, sj.ID, now, nextRun); err != nil {
			s.log.Error("failed to update scheduled job run times",
				slog.String("scheduled_job_id", sj.ID),
				slog.String("error", err.Error()),
			)
		}
	}
}

// dispatchScheduledJob resolves targets and creates individual jobs.
func (s *Scheduler) dispatchScheduledJob(ctx context.Context, sj *models.ScheduledJob, now time.Time) error {
	if sj.Target == nil {
		return fmt.Errorf("scheduled job %s has no target", sj.ID)
	}

	deviceIDs, err := s.resolveTargets(ctx, sj.TenantID, sj.Target)
	if err != nil {
		return fmt.Errorf("resolve targets: %w", err)
	}
	if len(deviceIDs) == 0 {
		s.log.Warn("scheduled job matched no devices",
			slog.String("scheduled_job_id", sj.ID))
		return nil
	}

	maxRetries := 0
	var retryJSON []byte
	if sj.RetryPolicy != nil {
		maxRetries = sj.RetryPolicy.MaxRetries
		retryJSON, _ = json.Marshal(sj.RetryPolicy)
	}

	for _, deviceID := range deviceIDs {
		jobID := models.NewJobID()
		_, err := s.pool.Exec(ctx,
			`INSERT INTO jobs (id, tenant_id, device_id, type, status, payload, retry_policy, max_retries, created_by, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			jobID, sj.TenantID, deviceID, sj.JobType, models.JobStatusQueued,
			sj.Payload, retryJSON, maxRetries, "scheduler:"+sj.ID, now,
		)
		if err != nil {
			return fmt.Errorf("create job for device %s: %w", deviceID, err)
		}
	}

	metrics.JobsEnqueuedTotal.WithLabelValues(sj.JobType, sj.TenantID).Add(float64(len(deviceIDs)))

	s.log.Info("scheduled job dispatched",
		slog.String("scheduled_job_id", sj.ID),
		slog.Int("device_count", len(deviceIDs)),
	)
	return nil
}

// resolveTargets expands group/tag/site IDs to device IDs, same logic as api/jobs.go.
func (s *Scheduler) resolveTargets(ctx context.Context, tenantID string, target *models.JobTarget) ([]string, error) {
	seen := make(map[string]bool)
	var deviceIDs []string

	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			deviceIDs = append(deviceIDs, id)
		}
	}

	for _, id := range target.DeviceIDs {
		add(id)
	}

	for _, groupID := range target.GroupIDs {
		rows, err := s.pool.Query(ctx,
			`SELECT dg.device_id FROM device_groups dg
			 JOIN devices d ON d.id = dg.device_id
			 WHERE dg.group_id = $1 AND d.tenant_id = $2`,
			groupID, tenantID,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			add(id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	for _, tagID := range target.TagIDs {
		rows, err := s.pool.Query(ctx,
			`SELECT dt.device_id FROM device_tags dt
			 JOIN devices d ON d.id = dt.device_id
			 WHERE dt.tag_id = $1 AND d.tenant_id = $2`,
			tagID, tenantID,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			add(id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	for _, siteID := range target.SiteIDs {
		rows, err := s.pool.Query(ctx,
			`SELECT ds.device_id FROM device_sites ds
			 JOIN devices d ON d.id = ds.device_id
			 WHERE ds.site_id = $1 AND d.tenant_id = $2`,
			siteID, tenantID,
		)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			add(id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	return deviceIDs, nil
}

// AlertCondition is the parsed structure from alert_rules.condition JSONB.
type AlertCondition struct {
	Type             string            `json:"type"`
	ThresholdMinutes int               `json:"threshold_minutes"`
	Scope            *models.JobTarget `json:"scope,omitempty"`
	Channel          string            `json:"channel,omitempty"`          // version_drift: release channel to compare against (default "stable")
	CooldownMinutes  int               `json:"cooldown_minutes,omitempty"` // minimum gap between repeat notifications; 0 = scheduler default
}

// inCooldown reports whether the rule fired recently enough that another
// notification should be suppressed. Without this, a persistent condition
// would re-notify on every tick (default 30s).
func (s *Scheduler) inCooldown(ruleID string, cond *AlertCondition, now time.Time) bool {
	cooldown := s.alertCooldown
	if cond.CooldownMinutes > 0 {
		cooldown = time.Duration(cond.CooldownMinutes) * time.Minute
	}
	last, ok := s.lastFired[ruleID]
	return ok && now.Sub(last) < cooldown
}

// recordFired remembers when a rule last notified, for cooldown enforcement.
func (s *Scheduler) recordFired(ruleID string, now time.Time) {
	s.lastFired[ruleID] = now
}

func (s *Scheduler) evaluateAlertRules(ctx context.Context, now time.Time) {
	rules, err := s.store.ListEnabledAlertRules(ctx)
	if err != nil {
		s.log.Error("failed to list enabled alert rules", slog.String("error", err.Error()))
		return
	}

	for _, rule := range rules {
		var cond AlertCondition
		if err := json.Unmarshal(rule.Condition, &cond); err != nil {
			s.log.Warn("invalid alert condition JSON",
				slog.String("rule_id", rule.ID),
				slog.String("error", err.Error()),
			)
			continue
		}

		if s.inCooldown(rule.ID, &cond, now) {
			continue
		}

		switch cond.Type {
		case "agent_offline":
			s.evaluateAgentOffline(ctx, &rule, &cond, now)
		case "version_drift":
			s.evaluateVersionDrift(ctx, &rule, &cond, now)
		default:
			s.log.Warn("unknown alert condition type",
				slog.String("rule_id", rule.ID),
				slog.String("type", cond.Type),
			)
		}
	}
}

func (s *Scheduler) evaluateAgentOffline(ctx context.Context, rule *models.AlertRule, cond *AlertCondition, now time.Time) {
	threshold := now.Add(-time.Duration(cond.ThresholdMinutes) * time.Minute)

	// If scope has targets, resolve to device IDs; otherwise check all devices for tenant
	var deviceIDs []string
	if cond.Scope != nil && (len(cond.Scope.DeviceIDs)+len(cond.Scope.GroupIDs)+len(cond.Scope.TagIDs)+len(cond.Scope.SiteIDs) > 0) {
		var err error
		deviceIDs, err = s.resolveTargets(ctx, rule.TenantID, cond.Scope)
		if err != nil {
			s.log.Error("failed to resolve alert scope",
				slog.String("rule_id", rule.ID),
				slog.String("error", err.Error()),
			)
			return
		}
	}

	var query string
	var args []any

	if len(deviceIDs) > 0 {
		query = `SELECT id, hostname FROM devices
				 WHERE tenant_id = $1 AND status != 'revoked' AND last_seen_at < $2
				 AND id = ANY($3)`
		args = []any{rule.TenantID, threshold, deviceIDs}
	} else {
		query = `SELECT id, hostname FROM devices
				 WHERE tenant_id = $1 AND status != 'revoked' AND last_seen_at < $2`
		args = []any{rule.TenantID, threshold}
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		s.log.Error("failed to query offline devices",
			slog.String("rule_id", rule.ID),
			slog.String("error", err.Error()),
		)
		return
	}
	defer rows.Close()

	var offlineDevices []string
	for rows.Next() {
		var id, hostname string
		if err := rows.Scan(&id, &hostname); err != nil {
			s.log.Error("failed to scan offline device", slog.String("error", err.Error()))
			continue
		}
		offlineDevices = append(offlineDevices, hostname+" ("+id+")")
	}
	if err := rows.Err(); err != nil {
		s.log.Error("failed to iterate offline devices", slog.String("error", err.Error()))
		return
	}

	if len(offlineDevices) == 0 {
		return
	}

	message := fmt.Sprintf("%d device(s) offline for >%d minutes: %s",
		len(offlineDevices), cond.ThresholdMinutes,
		truncateList(offlineDevices, 10))

	s.log.Warn("alert fired",
		slog.String("rule_id", rule.ID),
		slog.String("rule_name", rule.Name),
		slog.Int("offline_count", len(offlineDevices)),
	)

	s.recordFired(rule.ID, now)
	s.notifier.Send(ctx, rule, cond.Type, message)
}

// evaluateVersionDrift alerts when non-revoked devices report an agent
// version different from the latest published (non-yanked) version on the
// condition's release channel (default "stable"). Devices that have never
// reported a version are skipped.
func (s *Scheduler) evaluateVersionDrift(ctx context.Context, rule *models.AlertRule, cond *AlertCondition, now time.Time) {
	channel := cond.Channel
	if channel == "" {
		channel = models.ChannelStable
	}

	latest, err := s.store.GetLatestAgentVersion(ctx, channel)
	if err != nil {
		s.log.Error("failed to get latest agent version",
			slog.String("rule_id", rule.ID),
			slog.String("channel", channel),
			slog.String("error", err.Error()),
		)
		return
	}
	if latest == nil {
		return // no version published on this channel yet
	}

	// If scope has targets, resolve to device IDs; otherwise check all devices for tenant
	var deviceIDs []string
	if cond.Scope != nil && (len(cond.Scope.DeviceIDs)+len(cond.Scope.GroupIDs)+len(cond.Scope.TagIDs)+len(cond.Scope.SiteIDs) > 0) {
		deviceIDs, err = s.resolveTargets(ctx, rule.TenantID, cond.Scope)
		if err != nil {
			s.log.Error("failed to resolve alert scope",
				slog.String("rule_id", rule.ID),
				slog.String("error", err.Error()),
			)
			return
		}
	}

	var query string
	var args []any

	if len(deviceIDs) > 0 {
		query = `SELECT id, hostname, agent_version FROM devices
				 WHERE tenant_id = $1 AND status != 'revoked'
				 AND agent_version != '' AND agent_version != $2
				 AND id = ANY($3)`
		args = []any{rule.TenantID, latest.Version, deviceIDs}
	} else {
		query = `SELECT id, hostname, agent_version FROM devices
				 WHERE tenant_id = $1 AND status != 'revoked'
				 AND agent_version != '' AND agent_version != $2`
		args = []any{rule.TenantID, latest.Version}
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		s.log.Error("failed to query drifted devices",
			slog.String("rule_id", rule.ID),
			slog.String("error", err.Error()),
		)
		return
	}
	defer rows.Close()

	var drifted []string
	for rows.Next() {
		var id, hostname, agentVersion string
		if err := rows.Scan(&id, &hostname, &agentVersion); err != nil {
			s.log.Error("failed to scan drifted device", slog.String("error", err.Error()))
			continue
		}
		drifted = append(drifted, fmt.Sprintf("%s (%s) on %s", hostname, id, agentVersion))
	}
	if err := rows.Err(); err != nil {
		s.log.Error("failed to iterate drifted devices", slog.String("error", err.Error()))
		return
	}

	if len(drifted) == 0 {
		return
	}

	message := fmt.Sprintf("%d device(s) not on agent version %s (channel %s): %s",
		len(drifted), latest.Version, channel,
		truncateList(drifted, 10))

	s.log.Warn("alert fired",
		slog.String("rule_id", rule.ID),
		slog.String("rule_name", rule.Name),
		slog.Int("drifted_count", len(drifted)),
	)

	s.recordFired(rule.ID, now)
	s.notifier.Send(ctx, rule, cond.Type, message)
}

// truncateList returns at most n items joined by comma, with "..." if truncated.
func truncateList(items []string, n int) string {
	if len(items) <= n {
		result := ""
		for i, item := range items {
			if i > 0 {
				result += ", "
			}
			result += item
		}
		return result
	}
	result := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			result += ", "
		}
		result += items[i]
	}
	return result + ", ..."
}
