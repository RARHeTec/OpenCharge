package customer

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"gorm.io/gorm"
)

// holdRow is the durable downlink commitment per connector.
type holdRow struct {
	TenantID  string `gorm:"primaryKey"`
	OpenID    string `gorm:"primaryKey"`
	DeviceID  string `gorm:"primaryKey"`
	GunNo     int    `gorm:"primaryKey"`
	CardNo    string
	Amount    money.Money `gorm:"type:decimal(18,4)"`
	SessionID string
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (holdRow) TableName() string { return "c_wallet_hold" }

// withdrawRow is one withdrawal request.
type withdrawRow struct {
	ID             string `gorm:"primaryKey"`
	TenantID       string `gorm:"index:idx_withdraw_tenant_status"`
	OpenID         string `gorm:"index:idx_withdraw_user_open"`
	CardNo         string
	Amount         money.Money `gorm:"type:decimal(18,4)"`
	Fee            money.Money `gorm:"type:decimal(18,4)"`
	NetAmount      money.Money `gorm:"type:decimal(18,4)"`
	Status         string      `gorm:"index:idx_withdraw_tenant_status"`
	Reason         string
	ReviewOperator string
	ReviewNote     string
	ReviewedAt     *time.Time
	CreatedAt      time.Time `gorm:"index"`
	UpdatedAt      time.Time
	FinishedAt     *time.Time
}

func (withdrawRow) TableName() string { return "c_withdraw_order" }

// settingRow is a per-tenant key/value bucket. Values are JSON text so a new
// policy key never needs a migration.
type settingRow struct {
	TenantID  string `gorm:"primaryKey"`
	Key       string `gorm:"primaryKey"`
	Value     string `gorm:"type:text"`
	UpdatedAt time.Time
}

func (settingRow) TableName() string { return "tenant_setting" }

const withdrawSettingKey = "withdraw"

// migrateWithdraw creates the withdrawal tables and the single-flight index.
//
// The partial unique index is the enforcement of "one active withdrawal per
// user": a plain check-then-insert would let two concurrent submits freeze the
// same balance twice.
func (s *PGStore) migrateWithdraw() error {
	if err := s.db.AutoMigrate(&holdRow{}, &withdrawRow{}, &settingRow{}); err != nil {
		return err
	}
	return s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ux_withdraw_active
		ON c_withdraw_order (tenant_id, open_id)
		WHERE status IN ('pending_review','approved','refunding')`).Error
}

// ---- HoldStore ----

func (s *PGStore) UpsertHold(ctx context.Context, h WalletHold) error {
	row := holdRow{TenantID: h.TenantID, OpenID: h.OpenID, DeviceID: h.DeviceID,
		GunNo: h.GunNo, CardNo: h.CardNo, Amount: h.Amount, SessionID: h.SessionID,
		CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt}
	// Only the amount and timestamps are updated: the session id and start time
	// belong to the session that first took the hold.
	return s.db.WithContext(ctx).Save(&row).Error
}

func (s *PGStore) ListHoldsByUser(ctx context.Context, tenantID, openID string) ([]WalletHold, error) {
	var rows []holdRow
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND open_id = ?", tenantID, openID).
		Order("created_at").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rowsToHolds(rows), nil
}

func (s *PGStore) ListHolds(ctx context.Context, tenantID string, limit int) ([]WalletHold, error) {
	q := s.db.WithContext(ctx).Model(&holdRow{})
	if tenantID != "" {
		q = q.Where("tenant_id = ?", tenantID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	var rows []holdRow
	if err := q.Order("created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rowsToHolds(rows), nil
}

func (s *PGStore) ReleaseHold(ctx context.Context, tenantID, openID, deviceID string, gunNo int) error {
	return s.db.WithContext(ctx).Where(
		"tenant_id = ? AND open_id = ? AND device_id = ? AND gun_no = ?",
		tenantID, openID, deviceID, gunNo).Delete(&holdRow{}).Error
}

func (s *PGStore) SumHolds(ctx context.Context, tenantID, openID string) (money.Money, error) {
	var total string
	err := s.db.WithContext(ctx).Raw(
		`SELECT COALESCE(SUM(amount), 0)::text FROM c_wallet_hold
		 WHERE tenant_id = ? AND open_id = ?`, tenantID, openID).Scan(&total).Error
	if err != nil {
		return money.Zero(), err
	}
	return parseSum(total)
}

func rowsToHolds(rows []holdRow) []WalletHold {
	out := make([]WalletHold, 0, len(rows))
	for _, r := range rows {
		out = append(out, WalletHold{TenantID: r.TenantID, OpenID: r.OpenID,
			DeviceID: r.DeviceID, GunNo: r.GunNo, CardNo: r.CardNo, Amount: r.Amount,
			SessionID: r.SessionID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return out
}

// ---- WithdrawStore ----

func (s *PGStore) SaveWithdraw(ctx context.Context, o WithdrawOrder) error {
	err := s.db.WithContext(ctx).Create(&withdrawRow{
		ID: o.ID, TenantID: o.TenantID, OpenID: o.OpenID, CardNo: o.CardNo,
		Amount: o.Amount, Fee: o.Fee, NetAmount: o.NetAmount, Status: o.Status,
		Reason: o.Reason, ReviewOperator: o.ReviewOperator, ReviewNote: o.ReviewNote,
		ReviewedAt: o.ReviewedAt, CreatedAt: o.CreatedAt, UpdatedAt: o.CreatedAt,
		FinishedAt: o.FinishedAt,
	}).Error
	if err != nil && isUniqueViolation(err) {
		return ErrWithdrawPending
	}
	return err
}

func (s *PGStore) GetWithdraw(ctx context.Context, tenantID, id string) (WithdrawOrder, bool, error) {
	var r withdrawRow
	err := s.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return WithdrawOrder{}, false, nil
	}
	if err != nil {
		return WithdrawOrder{}, false, err
	}
	return rowToWithdraw(r), true, nil
}

func (s *PGStore) ListWithdrawsByUser(ctx context.Context, tenantID, openID string, limit, offset int) ([]WithdrawOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows []withdrawRow
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND open_id = ?", tenantID, openID).
		Order("created_at DESC").Limit(limit).Offset(offset).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return rowsToWithdraws(rows), nil
}

func (s *PGStore) ListWithdraws(ctx context.Context, tenantID string, f WithdrawFilter) ([]WithdrawOrder, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := s.db.WithContext(ctx).Model(&withdrawRow{}).Where("tenant_id = ?", tenantID)
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.OpenID != "" {
		q = q.Where("open_id = ?", f.OpenID)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("(open_id ILIKE ? OR card_no ILIKE ? OR id ILIKE ?)", like, like, like)
	}
	var rows []withdrawRow
	if err := q.Order("created_at DESC").Limit(limit).Offset(f.Offset).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rowsToWithdraws(rows), nil
}

func (s *PGStore) AdvanceWithdraw(ctx context.Context, tenantID, id, from, to string, p WithdrawPatch) (WithdrawOrder, bool, error) {
	updates := map[string]any{"status": to, "updated_at": time.Now()}
	if p.ReviewOperator != nil {
		updates["review_operator"] = *p.ReviewOperator
	}
	if p.ReviewNote != nil {
		updates["review_note"] = *p.ReviewNote
	}
	if p.ReviewedAt != nil {
		updates["reviewed_at"] = *p.ReviewedAt
	}
	if p.FinishedAt != nil {
		updates["finished_at"] = *p.FinishedAt
	}
	res := s.db.WithContext(ctx).Model(&withdrawRow{}).
		Where("id = ? AND tenant_id = ? AND status = ?", id, tenantID, from).
		Updates(updates)
	if res.Error != nil {
		return WithdrawOrder{}, false, res.Error
	}
	if res.RowsAffected == 0 {
		return WithdrawOrder{}, false, nil
	}
	o, ok, err := s.GetWithdraw(ctx, tenantID, id)
	return o, ok, err
}

func (s *PGStore) SumFrozen(ctx context.Context, tenantID, openID string) (money.Money, error) {
	var total string
	err := s.db.WithContext(ctx).Raw(
		`SELECT COALESCE(SUM(amount), 0)::text FROM c_withdraw_order
		 WHERE tenant_id = ? AND open_id = ?
		   AND status IN ('pending_review','approved','refunding')`,
		tenantID, openID).Scan(&total).Error
	if err != nil {
		return money.Zero(), err
	}
	return parseSum(total)
}

func (s *PGStore) SumSince(ctx context.Context, tenantID, openID string, since time.Time) (money.Money, int, error) {
	var row struct {
		Total string
		Count int
	}
	err := s.db.WithContext(ctx).Raw(
		`SELECT COALESCE(SUM(amount), 0)::text AS total, COUNT(*) AS count
		 FROM c_withdraw_order
		 WHERE tenant_id = ? AND open_id = ? AND created_at >= ?
		   AND status NOT IN ('rejected','canceled','failed')`,
		tenantID, openID, since).Scan(&row).Error
	if err != nil {
		return money.Zero(), 0, err
	}
	total, err := parseSum(row.Total)
	return total, row.Count, err
}

// ---- SettingsStore ----

func (s *PGStore) WithdrawSettings(ctx context.Context, tenantID string) (WithdrawSettings, error) {
	def := DefaultWithdrawSettings()
	var r settingRow
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND key = ?", tenantID, withdrawSettingKey).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	return decodeWithdrawSettings(r.Value, def)
}

func (s *PGStore) SaveWithdrawSettings(ctx context.Context, tenantID string, v WithdrawSettings) error {
	raw, err := encodeWithdrawSettings(v)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Save(&settingRow{TenantID: tenantID,
		Key: withdrawSettingKey, Value: raw, UpdatedAt: time.Now()}).Error
}

func rowsToWithdraws(rows []withdrawRow) []WithdrawOrder {
	out := make([]WithdrawOrder, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToWithdraw(r))
	}
	return out
}

func rowToWithdraw(r withdrawRow) WithdrawOrder {
	return WithdrawOrder{
		ID: r.ID, TenantID: r.TenantID, OpenID: r.OpenID, CardNo: r.CardNo,
		Amount: r.Amount, Fee: r.Fee, NetAmount: r.NetAmount, Status: r.Status,
		Reason: r.Reason, ReviewOperator: r.ReviewOperator, ReviewNote: r.ReviewNote,
		ReviewedAt: r.ReviewedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		FinishedAt: r.FinishedAt,
	}
}

// parseSum turns the ::text aggregate back into an exact Money. Scanning the
// numeric directly would depend on driver-specific type mapping.
func parseSum(s string) (money.Money, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return money.Zero(), nil
	}
	return money.ParseYuan(s)
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "ux_withdraw_active") ||
		strings.Contains(msg, "duplicate key value") ||
		strings.Contains(msg, "SQLSTATE 23505")
}
