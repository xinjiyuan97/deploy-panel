package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Slot names. An app always has exactly these two; "which one is live" is a
// weight, not a boolean, which is what makes gradual rollout possible.
const (
	SlotBlue  = "blue"
	SlotGreen = "green"
)

func OtherSlot(slot string) string {
	if slot == SlotBlue {
		return SlotGreen
	}
	return SlotBlue
}

type App struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	ExecArgs     string    `json:"exec_args"`
	Env          string    `json:"env"`
	Workdir      string    `json:"workdir"`
	PortEnv      string    `json:"port_env"`
	HealthPath   string    `json:"health_path"`
	BluePort     int       `json:"blue_port"`
	GreenPort    int       `json:"green_port"`
	ActiveSlot   string    `json:"active_slot"`
	CanaryWeight int       `json:"canary_weight"`
	CanaryHeader string    `json:"canary_header"`
	UpstreamName string    `json:"upstream_name"`
	Domain       string    `json:"domain"`
	ManageNginx  bool      `json:"manage_nginx"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Port returns the TCP port a given slot listens on.
func (a *App) Port(slot string) int {
	if slot == SlotGreen {
		return a.GreenPort
	}
	return a.BluePort
}

// IdleSlot is the slot not currently designated as stable — the one new
// releases are deployed into.
func (a *App) IdleSlot() string { return OtherSlot(a.ActiveSlot) }

type Release struct {
	ID         int64     `json:"id"`
	AppID      int64     `json:"app_id"`
	Version    string    `json:"version"`
	Filename   string    `json:"filename"`
	Path       string    `json:"path"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Notes      string    `json:"notes"`
	UploadedBy string    `json:"uploaded_by"`
	CreatedAt  time.Time `json:"created_at"`
}

type SlotState struct {
	AppID     int64     `json:"app_id"`
	Slot      string    `json:"slot"`
	ReleaseID *int64    `json:"release_id"`
	UpdatedAt time.Time `json:"updated_at"`
	Release   *Release  `json:"release,omitempty"`
}

type Deployment struct {
	ID         int64      `json:"id"`
	AppID      int64      `json:"app_id"`
	ReleaseID  *int64     `json:"release_id"`
	Slot       string     `json:"slot"`
	Status     string     `json:"status"`
	Log        string     `json:"log"`
	Actor      string     `json:"actor"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const appColumns = `id, name, description, exec_args, env, workdir, port_env, health_path,
	blue_port, green_port, active_slot, canary_weight, canary_header, upstream_name, domain,
	manage_nginx, created_at, updated_at`

func scanApp(row interface{ Scan(...any) error }) (*App, error) {
	var a App
	var manage int
	var created, updated string
	err := row.Scan(&a.ID, &a.Name, &a.Description, &a.ExecArgs, &a.Env, &a.Workdir, &a.PortEnv,
		&a.HealthPath, &a.BluePort, &a.GreenPort, &a.ActiveSlot, &a.CanaryWeight, &a.CanaryHeader,
		&a.UpstreamName, &a.Domain, &manage, &created, &updated)
	if err != nil {
		return nil, err
	}
	a.ManageNginx = manage == 1
	a.CreatedAt = parseTime(created)
	a.UpdatedAt = parseTime(updated)
	return &a, nil
}

func (s *Store) CreateApp(ctx context.Context, a *App) (*App, error) {
	ts := now()
	manage := 0
	if a.ManageNginx {
		manage = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO apps(name, description, exec_args, env, workdir, port_env, health_path,
			blue_port, green_port, active_slot, canary_weight, canary_header, upstream_name,
			domain, manage_nginx, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.Name, a.Description, a.ExecArgs, a.Env, a.Workdir, a.PortEnv, a.HealthPath,
		a.BluePort, a.GreenPort, a.ActiveSlot, a.CanaryWeight, a.CanaryHeader, a.UpstreamName,
		a.Domain, manage, ts, ts)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.AppByID(ctx, id)
}

func (s *Store) UpdateApp(ctx context.Context, a *App) error {
	manage := 0
	if a.ManageNginx {
		manage = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE apps SET description=?, exec_args=?, env=?, workdir=?, port_env=?, health_path=?,
			active_slot=?, canary_weight=?, canary_header=?, upstream_name=?, domain=?,
			manage_nginx=?, updated_at=? WHERE id=?`,
		a.Description, a.ExecArgs, a.Env, a.Workdir, a.PortEnv, a.HealthPath,
		a.ActiveSlot, a.CanaryWeight, a.CanaryHeader, a.UpstreamName, a.Domain,
		manage, now(), a.ID)
	return err
}

func (s *Store) AppByID(ctx context.Context, id int64) (*App, error) {
	a, err := scanApp(s.db.QueryRowContext(ctx, `SELECT `+appColumns+` FROM apps WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func (s *Store) AppByName(ctx context.Context, name string) (*App, error) {
	a, err := scanApp(s.db.QueryRowContext(ctx, `SELECT `+appColumns+` FROM apps WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func (s *Store) ListApps(ctx context.Context) ([]App, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+appColumns+` FROM apps ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []App{}
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteApp(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM apps WHERE id = ?`, id)
	return err
}

// UsedPorts returns every port already claimed by an app, so allocation can skip them.
func (s *Store) UsedPorts(ctx context.Context) (map[int]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT blue_port, green_port FROM apps`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	used := map[int]bool{}
	for rows.Next() {
		var b, g int
		if err := rows.Scan(&b, &g); err != nil {
			return nil, err
		}
		used[b] = true
		used[g] = true
	}
	return used, rows.Err()
}

// ---------------------------------------------------------------- releases

const releaseColumns = `id, app_id, version, filename, path, sha256, size, notes, uploaded_by, created_at`

func scanRelease(row interface{ Scan(...any) error }) (*Release, error) {
	var r Release
	var created string
	if err := row.Scan(&r.ID, &r.AppID, &r.Version, &r.Filename, &r.Path, &r.SHA256, &r.Size,
		&r.Notes, &r.UploadedBy, &created); err != nil {
		return nil, err
	}
	r.CreatedAt = parseTime(created)
	return &r, nil
}

func (s *Store) CreateRelease(ctx context.Context, r *Release) (*Release, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO releases(app_id, version, filename, path, sha256, size, notes, uploaded_by, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?)`,
		r.AppID, r.Version, r.Filename, r.Path, r.SHA256, r.Size, r.Notes, r.UploadedBy, now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.ReleaseByID(ctx, id)
}

func (s *Store) ReleaseByID(ctx context.Context, id int64) (*Release, error) {
	r, err := scanRelease(s.db.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM releases WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) ListReleases(ctx context.Context, appID int64) ([]Release, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+releaseColumns+` FROM releases WHERE app_id = ? ORDER BY id DESC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Release{}
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRelease(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM releases WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------- slot state

func (s *Store) SetSlotRelease(ctx context.Context, appID int64, slot string, releaseID int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO slot_state(app_id, slot, release_id, updated_at) VALUES(?,?,?,?)
		 ON CONFLICT(app_id, slot) DO UPDATE SET release_id = excluded.release_id, updated_at = excluded.updated_at`,
		appID, slot, releaseID, now())
	return err
}

func (s *Store) SlotStates(ctx context.Context, appID int64) (map[string]SlotState, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.app_id, s.slot, s.release_id, s.updated_at,
		        r.id, r.app_id, r.version, r.filename, r.path, r.sha256, r.size, r.notes, r.uploaded_by, r.created_at
		 FROM slot_state s LEFT JOIN releases r ON r.id = s.release_id
		 WHERE s.app_id = ?`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]SlotState{}
	for rows.Next() {
		var st SlotState
		var relID sql.NullInt64
		var updated string
		var rID, rAppID sql.NullInt64
		var rVersion, rFilename, rPath, rSHA, rNotes, rBy, rCreated sql.NullString
		var rSize sql.NullInt64
		if err := rows.Scan(&st.AppID, &st.Slot, &relID, &updated,
			&rID, &rAppID, &rVersion, &rFilename, &rPath, &rSHA, &rSize, &rNotes, &rBy, &rCreated); err != nil {
			return nil, err
		}
		if relID.Valid {
			v := relID.Int64
			st.ReleaseID = &v
		}
		st.UpdatedAt = parseTime(updated)
		if rID.Valid {
			st.Release = &Release{
				ID: rID.Int64, AppID: rAppID.Int64, Version: rVersion.String, Filename: rFilename.String,
				Path: rPath.String, SHA256: rSHA.String, Size: rSize.Int64, Notes: rNotes.String,
				UploadedBy: rBy.String, CreatedAt: parseTime(rCreated.String),
			}
		}
		out[st.Slot] = st
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- deployments

func (s *Store) StartDeployment(ctx context.Context, appID int64, releaseID *int64, slot, actor string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO deployments(app_id, release_id, slot, status, actor, started_at)
		 VALUES(?,?,?,'running',?,?)`, appID, releaseID, slot, actor, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) FinishDeployment(ctx context.Context, id int64, status, log string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE deployments SET status = ?, log = ?, finished_at = ? WHERE id = ?`,
		status, truncate(log, 64000), now(), id)
	return err
}

func (s *Store) ListDeployments(ctx context.Context, appID int64, limit int) ([]Deployment, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, app_id, release_id, slot, status, log, actor, started_at, finished_at
		 FROM deployments WHERE app_id = ? ORDER BY id DESC LIMIT ?`, appID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Deployment{}
	for rows.Next() {
		var d Deployment
		var relID sql.NullInt64
		var started string
		var finished sql.NullString
		if err := rows.Scan(&d.ID, &d.AppID, &relID, &d.Slot, &d.Status, &d.Log, &d.Actor, &started, &finished); err != nil {
			return nil, err
		}
		if relID.Valid {
			v := relID.Int64
			d.ReleaseID = &v
		}
		d.StartedAt = parseTime(started)
		d.FinishedAt = nullTime(finished)
		out = append(out, d)
	}
	return out, rows.Err()
}
