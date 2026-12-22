package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// PluginsSafeModeKey is the settings key persisting global plugin safe mode across restarts.
const PluginsSafeModeKey = "plugins_safe_mode"

// PluginRow holds persisted global state for one registered plugin.
type PluginRow struct {
	ID        string         `json:"id"`
	Enabled   bool           `json:"enabled"`
	Config    map[string]any `json:"config"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// TaskPluginRow holds a per-task plugin override (scope-based canary toggle).
type TaskPluginRow struct {
	TaskID    int64          `json:"task_id"`
	PluginID  string         `json:"plugin_id"`
	Enabled   bool           `json:"enabled"`
	Config    map[string]any `json:"config,omitempty"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// ListPluginRows returns all persisted global plugin rows ordered by ID.
func (d *DB) ListPluginRows(ctx context.Context) ([]PluginRow, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, enabled, config_json, updated_at FROM plugins ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list plugins: %w", err)
	}
	defer rows.Close()

	var out []PluginRow
	for rows.Next() {
		var (
			row PluginRow
			raw []byte
		)
		if err := rows.Scan(&row.ID, &row.Enabled, &raw, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan plugin row: %w", err)
		}
		cfg, err := decodePluginConfigJSON(raw)
		if err != nil {
			return nil, fmt.Errorf("decode plugin %q config: %w", row.ID, err)
		}
		row.Config = cfg
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate plugin rows: %w", err)
	}
	return out, nil
}

// UpsertPluginRow saves global enable state and config for one plugin.
func (d *DB) UpsertPluginRow(ctx context.Context, id string, enabled bool, cfg map[string]any) error {
	raw, err := encodePluginConfigJSON(cfg)
	if err != nil {
		return fmt.Errorf("encode plugin %q config: %w", id, err)
	}
	_, err = d.ExecContext(ctx, `
		INSERT INTO plugins (id, enabled, config_json, updated_at)
		VALUES ($1, $2, $3::jsonb, CURRENT_TIMESTAMP)
		ON CONFLICT (id) DO UPDATE
		SET enabled = EXCLUDED.enabled,
		    config_json = EXCLUDED.config_json,
		    updated_at = CURRENT_TIMESTAMP`,
		id, enabled, string(raw),
	)
	if err != nil {
		return fmt.Errorf("upsert plugin %q: %w", id, err)
	}
	return nil
}

// ListTaskPlugins returns all per-task plugin overrides for taskID.
func (d *DB) ListTaskPlugins(ctx context.Context, taskID int64) ([]TaskPluginRow, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT task_id, plugin_id, enabled, config_json, updated_at
		FROM task_plugins
		WHERE task_id = $1
		ORDER BY plugin_id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list task plugins for task %d: %w", taskID, err)
	}
	defer rows.Close()

	var out []TaskPluginRow
	for rows.Next() {
		var (
			tp  TaskPluginRow
			raw []byte
		)
		if err := rows.Scan(&tp.TaskID, &tp.PluginID, &tp.Enabled, &raw, &tp.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan task plugin row: %w", err)
		}
		if len(raw) > 0 {
			cfg, err := decodePluginConfigJSON(raw)
			if err != nil {
				return nil, fmt.Errorf("decode task plugin %q config: %w", tp.PluginID, err)
			}
			tp.Config = cfg
		}
		out = append(out, tp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate task plugin rows: %w", err)
	}
	return out, nil
}

// UpsertTaskPlugin saves a per-task plugin override.
func (d *DB) UpsertTaskPlugin(ctx context.Context, taskID int64, pluginID string, enabled bool, cfg map[string]any) error {
	var rawArg any
	if cfg != nil {
		raw, err := encodePluginConfigJSON(cfg)
		if err != nil {
			return fmt.Errorf("encode task plugin %q config: %w", pluginID, err)
		}
		rawArg = string(raw)
	}
	_, err := d.ExecContext(ctx, `
		INSERT INTO task_plugins (task_id, plugin_id, enabled, config_json, updated_at)
		VALUES ($1, $2, $3, $4::jsonb, CURRENT_TIMESTAMP)
		ON CONFLICT (task_id, plugin_id) DO UPDATE
		SET enabled = EXCLUDED.enabled,
		    config_json = EXCLUDED.config_json,
		    updated_at = CURRENT_TIMESTAMP`,
		taskID, pluginID, enabled, rawArg,
	)
	if err != nil {
		return fmt.Errorf("upsert task plugin (%d, %q): %w", taskID, pluginID, err)
	}
	return nil
}

// DeleteTaskPlugin clears a task-specific override so the task inherits global state.
func (d *DB) DeleteTaskPlugin(ctx context.Context, taskID int64, pluginID string) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM task_plugins WHERE task_id = $1 AND plugin_id = $2`, taskID, pluginID); err != nil {
		return fmt.Errorf("delete task plugin (%d, %q): %w", taskID, pluginID, err)
	}
	return nil
}

// GetPluginsSafeMode reads the persisted global safe-mode flag (defaults to false).
func (d *DB) GetPluginsSafeMode() (bool, error) {
	v, ok, err := d.GetSetting(PluginsSafeModeKey)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", PluginsSafeModeKey, err)
	}
	return ok && v == "true", nil
}

// SetPluginsSafeMode persists the global safe-mode flag.
func (d *DB) SetPluginsSafeMode(on bool) error {
	val := "false"
	if on {
		val = "true"
	}
	if err := d.SetSetting(PluginsSafeModeKey, val); err != nil {
		return fmt.Errorf("write %s: %w", PluginsSafeModeKey, err)
	}
	return nil
}

func encodePluginConfigJSON(cfg map[string]any) ([]byte, error) {
	if len(cfg) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(cfg)
}

func decodePluginConfigJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return map[string]any{}, nil
	}
	return out, nil
}
