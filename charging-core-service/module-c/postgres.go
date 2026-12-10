package customer

import (
	"context"
	"errors"
	"fmt"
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
	CardNo           string `gorm:"uniqueIndex"`
	CardStartEnabled bool
	CreatedAt        time.Time
}

func (customerRow) TableName() string { return "c_customer" }

type rechargeRow struct {
	ID        string `gorm:"primaryKey"`
	TenantID  string `gorm:"index"`
	UserID    string `gorm:"index"`
	CardNo    string
	Amount    money.Money `gorm:"type:decimal(18,4)"`
	Status    string
	PayToken  string
	CreatedAt time.Time
	PaidAt    *time.Time
}

func (rechargeRow) TableName() string { return "c_recharge_order" }

// AutoMigrate is called by the composition root when -dsn is configured.
func (s *PGStore) AutoMigrate() error {
	return s.db.AutoMigrate(&customerRow{}, &rechargeRow{})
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
	return s.db.WithContext(ctx).Create(&customerRow{
		ID: c.ID, TenantID: c.TenantID, OpenID: c.OpenID, CardNo: c.CardNo,
		CardStartEnabled: c.CardStartEnabled, CreatedAt: c.CreatedAt,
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

func (s *PGStore) SaveOrder(ctx context.Context, o RechargeOrder) error {
	return s.db.WithContext(ctx).Create(&rechargeRow{
		ID: o.ID, TenantID: o.TenantID, UserID: o.UserID, CardNo: o.CardNo,
		Amount: o.Amount, Status: o.Status, PayToken: o.PayToken, CreatedAt: o.CreatedAt,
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
	return Customer{ID: r.ID, TenantID: r.TenantID, OpenID: r.OpenID, CardNo: r.CardNo,
		CardStartEnabled: r.CardStartEnabled, CreatedAt: r.CreatedAt}
}

func rowToOrder(r rechargeRow) RechargeOrder {
	return RechargeOrder{ID: r.ID, TenantID: r.TenantID, UserID: r.UserID, CardNo: r.CardNo,
		Amount: r.Amount, Status: r.Status, PayToken: r.PayToken,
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
