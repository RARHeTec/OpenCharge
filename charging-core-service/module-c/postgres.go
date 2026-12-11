package customer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RARHeTec/OpenCharge/charging-common/money"
	"github.com/RARHeTec/OpenCharge/charging-core-service/storage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PGStore persists customer identities and recharge intents in PostgreSQL.
// It reuses the storage package's connection so one DSN serves all modules.
type PGStore struct {
	db *gorm.DB
}

func NewPGStore(s *storage.PGStore) *PGStore { return &PGStore{db: s.DB()} }

type customerRow struct {
	ID               string `gorm:"primaryKey"`
	TenantID         string `gorm:"index"`
	OpenID           string `gorm:"index"`
	UnionID          string `gorm:"index"`
	Nickname         string
	Avatar           string
	CardNo           string `gorm:"uniqueIndex"`
	CardStartEnabled bool
	// default:enabled backfills existing rows during AutoMigrate, so a
	// production upgrade never locks every customer out.
	Status       string `gorm:"default:enabled;index"`
	StatusReason string
	Remark       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	UpdatedBy    string
}

func (customerRow) TableName() string { return "c_customer" }

type rechargeRow struct {
	ID       string `gorm:"primaryKey"`
	TenantID string `gorm:"index"`
	UserID   string `gorm:"index"`
	CardNo   string
	Amount   money.Money `gorm:"type:decimal(18,4)"`
	Status   string
	PayToken string
	// Default keeps every row written before these columns existed readable as
	// a WeChat top-up, which is what it was.
	Channel   string `gorm:"default:wechat"`
	Operator  string
	Reason    string
	CreatedAt time.Time
	PaidAt    *time.Time
}

func (rechargeRow) TableName() string { return "c_recharge_order" }

// eventRow is the append-only C-end audit trail: who was assigned which card
// number and when, plus wallet provisioning. Never updated, never deleted.
type eventRow struct {
	ID        string `gorm:"primaryKey"`
	TenantID  string `gorm:"index"`
	OpenID    string `gorm:"index"`
	CardNo    string
	Action    string `gorm:"index"`
	Actor     string
	IP        string
	Detail    string
	CreatedAt time.Time `gorm:"index"`
}

func (eventRow) TableName() string { return "c_customer_event" }

// AutoMigrate is called by the composition root when -dsn is configured.
func (s *PGStore) AutoMigrate() error {
	if err := s.db.AutoMigrate(&customerRow{}, &rechargeRow{}, &eventRow{}); err != nil {
		return err
	}
	return s.migrateWithdraw()
}

// WriteEvent appends one audit row. A duplicate primary key is the only failure
// mode and it is harmless: the record already exists.
func (s *PGStore) WriteEvent(ctx context.Context, e CustomerEvent) error {
	return s.db.WithContext(ctx).Create(&eventRow{
		ID: e.ID, TenantID: e.TenantID, OpenID: e.OpenID, CardNo: e.CardNo,
		Action: e.Action, Actor: e.Actor, IP: e.IP, Detail: e.Detail,
		CreatedAt: e.CreatedAt,
	}).Error
}

// EnsureWallet inserts a zero-balance wallet if and only if none exists.
//
// ON CONFLICT DO NOTHING is deliberate: a plain upsert would let two concurrent
// first authorizations write principal=0 over an already funded wallet. The
// bool result tells the caller whether this call created the row (for audit).
func (s *PGStore) EnsureWallet(ctx context.Context, tenantID, userID string) (bool, error) {
	res := s.db.WithContext(ctx).Exec(
		`INSERT INTO wallet (user_id, tenant_id, principal, bonus)
		 VALUES (?, ?, 0, 0) ON CONFLICT (user_id, tenant_id) DO NOTHING`,
		userID, tenantID)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

func (s *PGStore) FindByOpenID(ctx context.Context, tenantID, openID string) (Customer, bool, error) {
	var r customerRow
	err := s.db.WithContext(ctx).Where("id = ?", customerID(tenantID, openID)).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Customer{}, false, nil
	}
	if err != nil {
		return Customer{}, false, err
	}
	return rowToCustomer(r), true, nil
}

func (s *PGStore) Save(ctx context.Context, c Customer) error {
	status, err := NormalizeStatus(c.Status)
	if err != nil {
		return err
	}
	// Upsert: authorization refreshes the profile of an existing customer.
	// Status/remark are deliberately NOT in the update list: a WeChat login
	// must never re-enable an account an operator disabled.
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"union_id", "nickname", "avatar",
		}),
	}).Create(&customerRow{
		ID: c.ID, TenantID: c.TenantID, OpenID: c.OpenID,
		UnionID: c.UnionID, Nickname: c.Nickname, Avatar: c.Avatar,
		CardNo: c.CardNo, CardStartEnabled: c.CardStartEnabled,
		Status: status, CreatedAt: c.CreatedAt, UpdatedAt: c.CreatedAt,
	}).Error
}

func (s *PGStore) NextCardSeq(ctx context.Context, tenantID string) (int64, error) {
	// A PostgreSQL sequence is atomic across nodes and survives restarts.
	seqName := "c_card_seq_" + sanitizeSeqName(tenantID)
	if err := s.db.WithContext(ctx).Exec(fmt.Sprintf("CREATE SEQUENCE IF NOT EXISTS %s", seqName)).Error; err != nil {
		return 0, err
	}
	var next int64
	if err := s.db.WithContext(ctx).Raw(fmt.Sprintf("SELECT nextval('%s')", seqName)).Scan(&next).Error; err != nil {
		return 0, err
	}
	return next, nil
}

func (s *PGStore) SetCardStart(ctx context.Context, tenantID, userID string, enabled bool) (Customer, bool, error) {
	var r customerRow
	err := s.db.WithContext(ctx).Where("id = ?", customerID(tenantID, userID)).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Customer{}, false, nil
	}
	if err != nil {
		return Customer{}, false, err
	}
	r.CardStartEnabled = enabled
	if err := s.db.WithContext(ctx).Save(&r).Error; err != nil {
		return Customer{}, false, err
	}
	return rowToCustomer(r), true, nil
}

func (s *PGStore) List(ctx context.Context, tenantID string, f ListFilter) ([]Customer, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := s.db.WithContext(ctx).Model(&customerRow{}).Where("tenant_id = ?", tenantID)
	if f.Status != "" {
		status, err := NormalizeStatus(f.Status)
		if err != nil {
			return nil, err
		}
		// '' is the pre-migration state and means enabled.
		if status == CustomerEnabled {
			q = q.Where("(status = ? OR status = '')", status)
		} else {
			q = q.Where("status = ?", status)
		}
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("(open_id ILIKE ? OR card_no ILIKE ? OR nickname ILIKE ?)", like, like, like)
	}
	var rows []customerRow
	if err := q.Order("created_at DESC").Limit(limit).Offset(f.Offset).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Customer, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToCustomer(r))
	}
	return out, nil
}

func (s *PGStore) Get(ctx context.Context, tenantID, userID string) (Customer, bool, error) {
	return s.find(ctx, tenantID, userID)
}

func (s *PGStore) Update(ctx context.Context, tenantID, userID string, p UserPatch) (Customer, bool, error) {
	if p.Status != nil {
		if _, err := NormalizeStatus(*p.Status); err != nil {
			return Customer{}, false, err
		}
	}
	var r customerRow
	err := s.db.WithContext(ctx).Where("id = ?", customerID(tenantID, userID)).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Customer{}, false, nil
	}
	if err != nil {
		return Customer{}, false, err
	}
	c := rowToCustomer(r)
	applyUserPatch(&c, p)
	updates := map[string]any{
		"nickname":           c.Nickname,
		"remark":             c.Remark,
		"status":             c.Status,
		"status_reason":      c.StatusReason,
		"card_start_enabled": c.CardStartEnabled,
		"updated_at":         time.Now(),
		"updated_by":         p.Operator,
	}
	if err := s.db.WithContext(ctx).Model(&customerRow{}).
		Where("id = ?", r.ID).Updates(updates).Error; err != nil {
		return Customer{}, false, err
	}
	return s.find(ctx, tenantID, userID)
}

func (s *PGStore) find(ctx context.Context, tenantID, userID string) (Customer, bool, error) {
	var r customerRow
	err := s.db.WithContext(ctx).Where("id = ?", customerID(tenantID, userID)).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Customer{}, false, nil
	}
	if err != nil {
		return Customer{}, false, err
	}
	return rowToCustomer(r), true, nil
}

func (s *PGStore) SaveOrder(ctx context.Context, o RechargeOrder) error {
	// A manual top-up derives its order id from the request id, so a replayed
	// submit lands on the same primary key. Doing nothing on conflict keeps the
	// audit trail single-row instead of raising a duplicate-key error.
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&rechargeRow{
		ID: o.ID, TenantID: o.TenantID, UserID: o.UserID, CardNo: o.CardNo,
		Amount: o.Amount, Status: o.Status, PayToken: o.PayToken,
		Channel: o.Channel, Operator: o.Operator, Reason: o.Reason,
		CreatedAt: o.CreatedAt, PaidAt: o.PaidAt,
	}).Error
}

func (s *PGStore) GetOrder(ctx context.Context, tenantID, id string) (RechargeOrder, bool, error) {
	var r rechargeRow
	err := s.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).First(&r).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return RechargeOrder{}, false, nil
	}
	if err != nil {
		return RechargeOrder{}, false, err
	}
	return rowToOrder(r), true, nil
}

func (s *PGStore) MarkPaid(ctx context.Context, tenantID, id string, at time.Time) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var r rechargeRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND tenant_id = ?", id, tenantID).First(&r).Error; err != nil {
			return err
		}
		if r.Status == "paid" {
			return nil
		}
		r.Status = "paid"
		r.PaidAt = &at
		if err := tx.Save(&r).Error; err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

func rowToCustomer(r customerRow) Customer {
	// Normalise the pre-migration empty status so every caller sees an
	// explicit state instead of an ambiguous zero value.
	status, err := NormalizeStatus(r.Status)
	if err != nil {
		status = CustomerDisabled
	}
	return Customer{ID: r.ID, TenantID: r.TenantID, OpenID: r.OpenID,
		UnionID: r.UnionID, Nickname: r.Nickname, Avatar: r.Avatar, CardNo: r.CardNo,
		CardStartEnabled: r.CardStartEnabled,
		Status:           status, StatusReason: r.StatusReason, Remark: r.Remark,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, UpdatedBy: r.UpdatedBy}
}

func rowToOrder(r rechargeRow) RechargeOrder {
	return RechargeOrder{ID: r.ID, TenantID: r.TenantID, UserID: r.UserID, CardNo: r.CardNo,
		Amount: r.Amount, Status: r.Status, PayToken: r.PayToken,
		Channel: r.Channel, Operator: r.Operator, Reason: r.Reason,
		CreatedAt: r.CreatedAt, PaidAt: r.PaidAt}
}

// sanitizeSeqName keeps a tenant id safe inside a SQL identifier.
func sanitizeSeqName(tenantID string) string {
	out := make([]byte, 0, len(tenantID))
	for i := 0; i < len(tenantID); i++ {
		c := tenantID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			out = append(out, c)
		} else {
			out = append(out, '_')
		}
	}
	if len(out) == 0 {
		return "default"
	}
	return string(out)
}
