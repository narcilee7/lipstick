package sqlite

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/sqlite/model"
)

// Repositories are the DTO ⇄ domain boundary. They are intentionally thin:
// query building, conflict handling and scanning belong to GORM, and the domain
// never sees a gorm tag (ADR-0007).

// --- session ---

type sessionRepo struct{ db *gorm.DB }

func toSessionDTO(rec storage.SessionRecord) model.Session {
	return model.Session{
		ID:              rec.ID,
		AgentInstanceID: rec.AgentInstanceID,
		Name:            rec.Name,
		Provider:        rec.Provider,
		Model:           rec.Model,
		RefDriver:       rec.RefDriver,
		RefValue:        rec.RefValue,
		CreatedAt:       toNanos(rec.CreatedAt),
		UpdatedAt:       toNanos(rec.UpdatedAt),
	}
}

func fromSessionDTO(d model.Session) storage.SessionRecord {
	return storage.SessionRecord{
		ID:              d.ID,
		AgentInstanceID: d.AgentInstanceID,
		Name:            d.Name,
		Provider:        d.Provider,
		Model:           d.Model,
		RefDriver:       d.RefDriver,
		RefValue:        d.RefValue,
		CreatedAt:       fromNanos(d.CreatedAt),
		UpdatedAt:       fromNanos(d.UpdatedAt),
	}
}

func (r sessionRepo) Upsert(ctx context.Context, rec storage.SessionRecord) error {
	dto := toSessionDTO(rec)
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		// created_at is deliberately absent: a session's birth time is
		// immutable across updates.
		DoUpdates: clause.AssignmentColumns([]string{
			"agent_instance_id", "name", "provider", "model", "ref_driver", "ref_value", "updated_at",
		}),
	}).Create(&dto).Error
}

func (r sessionRepo) Get(ctx context.Context, id string) (storage.SessionRecord, error) {
	var dto model.Session
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(&dto).Error; err != nil {
		return storage.SessionRecord{}, translateErr(err)
	}
	return fromSessionDTO(dto), nil
}

func (r sessionRepo) List(ctx context.Context) ([]storage.SessionRecord, error) {
	var dtos []model.Session
	if err := r.db.WithContext(ctx).Order("created_at DESC, id DESC").Find(&dtos).Error; err != nil {
		return nil, err
	}
	out := make([]storage.SessionRecord, 0, len(dtos))
	for _, d := range dtos {
		out = append(out, fromSessionDTO(d))
	}
	return out, nil
}

func (r sessionRepo) Delete(ctx context.Context, id string) error {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&model.Session{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return storage.ErrNotFound
	}
	return nil
}

func (r sessionRepo) ListByInstance(ctx context.Context, agentInstanceID string) ([]storage.SessionRecord, error) {
	var dtos []model.Session
	if err := r.db.WithContext(ctx).
		Where("agent_instance_id = ?", agentInstanceID).
		Order("created_at, id").
		Find(&dtos).Error; err != nil {
		return nil, err
	}
	out := make([]storage.SessionRecord, 0, len(dtos))
	for _, d := range dtos {
		out = append(out, fromSessionDTO(d))
	}
	return out, nil
}

// --- identity ---

type identityRepo struct{ db *gorm.DB }

func (r identityRepo) UpsertPrincipal(ctx context.Context, rec storage.PrincipalRecord) error {
	dto := model.Principal{
		ID:          rec.ID,
		DisplayName: rec.DisplayName,
		CreatedAt:   toNanos(rec.CreatedAt),
		UpdatedAt:   toNanos(rec.UpdatedAt),
	}
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"display_name", "updated_at"}),
	}).Create(&dto).Error
}

func (r identityRepo) GetPrincipal(ctx context.Context, id string) (storage.PrincipalRecord, error) {
	var dto model.Principal
	if err := r.db.WithContext(ctx).Where("id = ?", id).Take(&dto).Error; err != nil {
		return storage.PrincipalRecord{}, translateErr(err)
	}
	return storage.PrincipalRecord{
		ID:          dto.ID,
		DisplayName: dto.DisplayName,
		CreatedAt:   fromNanos(dto.CreatedAt),
		UpdatedAt:   fromNanos(dto.UpdatedAt),
	}, nil
}

func (r identityRepo) Bind(ctx context.Context, b storage.IdentityBinding) error {
	dto := model.IdentityBinding{
		Channel:     b.Channel,
		UserID:      b.UserID,
		PrincipalID: b.PrincipalID,
		CreatedAt:   toNanos(b.CreatedAt),
	}
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "channel"}, {Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"principal_id"}),
	}).Create(&dto).Error
}

func (r identityRepo) Lookup(ctx context.Context, channelName, userID string) (storage.IdentityBinding, error) {
	var dto model.IdentityBinding
	if err := r.db.WithContext(ctx).
		Where("channel = ? AND user_id = ?", channelName, userID).
		Take(&dto).Error; err != nil {
		return storage.IdentityBinding{}, translateErr(err)
	}
	return storage.IdentityBinding{
		Channel:     dto.Channel,
		UserID:      dto.UserID,
		PrincipalID: dto.PrincipalID,
		CreatedAt:   fromNanos(dto.CreatedAt),
	}, nil
}

func (r identityRepo) ListByIdentity(ctx context.Context, principalID string) ([]storage.IdentityBinding, error) {
	var dtos []model.IdentityBinding
	if err := r.db.WithContext(ctx).
		Where("principal_id = ?", principalID).
		Order("channel, user_id").
		Find(&dtos).Error; err != nil {
		return nil, err
	}
	out := make([]storage.IdentityBinding, 0, len(dtos))
	for _, d := range dtos {
		out = append(out, storage.IdentityBinding{
			Channel:     d.Channel,
			UserID:      d.UserID,
			PrincipalID: d.PrincipalID,
			CreatedAt:   fromNanos(d.CreatedAt),
		})
	}
	return out, nil
}

// --- route ---

type routeRepo struct{ db *gorm.DB }

func toRouteDTO(rec storage.RouteRecord) model.Route {
	return model.Route{
		SessionKey:      rec.SessionKey,
		AgentInstanceID: rec.AgentInstanceID,
		Channel:         rec.Channel,
		SurfaceKind:     rec.SurfaceKind,
		SurfaceID:       rec.SurfaceID,
		SessionID:       rec.SessionID,
		CreatedAt:       toNanos(rec.CreatedAt),
		UpdatedAt:       toNanos(rec.UpdatedAt),
	}
}

func fromRouteDTO(d model.Route) storage.RouteRecord {
	return storage.RouteRecord{
		SessionKey:      d.SessionKey,
		AgentInstanceID: d.AgentInstanceID,
		Channel:         d.Channel,
		SurfaceKind:     d.SurfaceKind,
		SurfaceID:       d.SurfaceID,
		SessionID:       d.SessionID,
		CreatedAt:       fromNanos(d.CreatedAt),
		UpdatedAt:       fromNanos(d.UpdatedAt),
	}
}

func (r routeRepo) Put(ctx context.Context, rec storage.RouteRecord) error {
	dto := toRouteDTO(rec)
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "session_key"}},
		// created_at omitted on purpose: a rebound session must not look
		// newly created.
		DoUpdates: clause.AssignmentColumns([]string{
			"agent_instance_id", "channel", "surface_kind", "surface_id", "session_id", "updated_at",
		}),
	}).Create(&dto).Error
}

func (r routeRepo) Get(ctx context.Context, sessionKey string) (storage.RouteRecord, error) {
	var dto model.Route
	if err := r.db.WithContext(ctx).Where("session_key = ?", sessionKey).Take(&dto).Error; err != nil {
		return storage.RouteRecord{}, translateErr(err)
	}
	return fromRouteDTO(dto), nil
}

func (r routeRepo) BySession(ctx context.Context, sessionID string) (storage.RouteRecord, error) {
	var dto model.Route
	if err := r.db.WithContext(ctx).
		Where("session_id = ?", sessionID).
		Order("session_key").
		Take(&dto).Error; err != nil {
		return storage.RouteRecord{}, translateErr(err)
	}
	return fromRouteDTO(dto), nil
}

func (r routeRepo) ListByInstance(ctx context.Context, agentInstanceID string) ([]storage.RouteRecord, error) {
	var dtos []model.Route
	if err := r.db.WithContext(ctx).
		Where("agent_instance_id = ?", agentInstanceID).
		Order("session_key").
		Find(&dtos).Error; err != nil {
		return nil, err
	}
	out := make([]storage.RouteRecord, 0, len(dtos))
	for _, d := range dtos {
		out = append(out, fromRouteDTO(d))
	}
	return out, nil
}
