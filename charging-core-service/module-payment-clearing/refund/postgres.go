package refund

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PGStore persists payments and refunds in PostgreSQL. ReserveRefund runs the
// cumulative check, refund increment, pending refund and idempotency insert in
// ONE transaction with a FOR UPDATE row lock on the payment (gate 2 + 3 + 4).
type PGStore struct {
	db *gorm.DB
}

func NewPGStore(db *gorm.DB) *PGStore { return &PGStore{db: db} }

type paymentRow struct {
	ID              string `gorm:"primaryKey"`
	TenantID        string `gorm:"index;index:uq_payment_trade,priority:1"`
	UserID          string `gorm:"index"`
	OutTradeNo      string `gorm:"index:uq_payment_trade,priority:2"`
	WxTransactionID string
	MerchantID      string
	Source          string
	AmountCents     int64
	RefundedCents   int64
	Status          string
	CreatedAt       time.Time
	PaidAt          *time.Time
}

func (paymentRow) TableName() string { return "payment" }

type refundRow struct {
	ID           string `gorm:"primaryKey"`
	TenantID     string `gorm:"index"`
	PaymentID    string `gorm:"index"`
	OrderID      string
	OutRefundNo  string `gorm:"uniqueIndex"`
	WxRefundID   string
	AmountCents  int64
	Status       string
	Reason       string
	Operator     string
	TraceID      string
	CreatedAt    time.Time
	NotifiedAt   *time.Time
}

func (refundRow) TableName() string { return "payment_refund" }

type appliedRefundRow struct {
	OutRefundNo string `gorm:"primaryKey"`
	TenantID    string
	CreatedAt   time.Time
}

func (appliedRefundRow) TableName() string { return "applied_refund" }

func (s *PGStore) AutoMigrate() error {
	return s.db.AutoMigrate(&paymentRow{}, &refundRow{}, &appliedRefundRow{})
}

func (s *PGStore) SavePayment(ctx context.Context, p Payment) error {
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&paymentRow{
		ID: p.ID, TenantID: p.TenantID, UserID: p.UserID, OutTradeNo: p.OutTradeNo,
		WxTransactionID: p.WxTransactionID, MerchantID: p.MerchantID, Source: p.Source,
		AmountCents: p.AmountCents, RefundedCents: p.RefundedCents, Status: p.Status,
		CreatedAt: p.CreatedAt, PaidAt: p.PaidAt,
	}).Error
}

func (s *PGStore) GetPayment(ctx context.Context, tenantID, id string) (Payment, bool, error) {
	var row paymentRow
	err := s.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Payment{}, false, nil
	}
	if err != nil {
		return Payment{}, false, err
	}
	return rowToPayment(row), true, nil
}

func (s *PGStore) GetPaymentByTradeNo(ctx context.Context, tenantID, outTradeNo string) (Payment, bool, error) {
	var row paymentRow
	err := s.db.WithContext(ctx).Where("out_trade_no = ? AND tenant_id = ?", outTradeNo, tenantID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Payment{}, false, nil
	}
	if err != nil {
		return Payment{}, false, err
	}
	return rowToPayment(row), true, nil
}

func (s *PGStore) ListPayments(ctx context.Context, tenantID string) ([]Payment, error) {
	var rows []paymentRow
	if err := s.db.WithContext(ctx).Where("tenant_id = ?", tenantID).Order("created_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Payment, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToPayment(r))
	}
	return out, nil
}

func (s *PGStore) ReserveRefund(ctx context.Context, p Payment, r Refund) (Refund, bool, error) {
	var created bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Gate 4 first: idempotency key. A conflict means replay; return without
		// touching the payment or calling the gateway.
		var applied appliedRefundRow
		err := tx.Where("out_refund_no = ?", r.OutRefundNo).First(&applied).Error
		if err == nil {
			var existing refundRow
			if err := tx.Where("out_refund_no = ?", r.OutRefundNo).First(&existing).Error; err != nil {
				return err
			}
			return nil // created stays false
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		// Gate 2: lock the payment row for the duration of this transaction.
		var row paymentRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND tenant_id = ?", p.ID, p.TenantID).First(&row).Error; err != nil {
			return ErrPaymentNotFound
		}
		// Gate 3: cumulative check in cents, under the lock.
		refundable := row.AmountCents - row.RefundedCents
		if r.AmountCents <= 0 || r.AmountCents > refundable {
			return ErrExceedsRefundable
		}
		row.RefundedCents += r.AmountCents
		if row.RefundedCents == row.AmountCents {
			row.Status = "refunded"
		} else {
			row.Status = "partial_refunded"
		}
		if err := tx.Model(&paymentRow{}).Where("id = ?", row.ID).
			Update("refunded_cents", row.RefundedCents).Error; err != nil {
			return err
		}
		if err := tx.Model(&paymentRow{}).Where("id = ?", row.ID).
			Update("status", row.Status).Error; err != nil {
			return err
		}
		if err := tx.Create(&refundRow{
			ID: r.ID, TenantID: r.TenantID, PaymentID: r.PaymentID, OrderID: r.OrderID,
			OutRefundNo: r.OutRefundNo, AmountCents: r.AmountCents, Status: r.Status,
			Reason: r.Reason, Operator: r.Operator, TraceID: r.TraceID, CreatedAt: r.CreatedAt,
		}).Error; err != nil {
			return err
		}
		if err := tx.Create(&appliedRefundRow{OutRefundNo: r.OutRefundNo,
			TenantID: r.TenantID, CreatedAt: r.CreatedAt}).Error; err != nil {
			return err
		}
		created = true
		return nil
	})
	return r, created, err
}

func (s *PGStore) GetRefund(ctx context.Context, tenantID, outRefundNo string) (Refund, bool, error) {
	var row refundRow
	err := s.db.WithContext(ctx).Where("out_refund_no = ? AND tenant_id = ?", outRefundNo, tenantID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Refund{}, false, nil
	}
	if err != nil {
		return Refund{}, false, err
	}
	return rowToRefund(row), true, nil
}

func (s *PGStore) ListRefunds(ctx context.Context, tenantID, paymentID string) ([]Refund, error) {
	var rows []refundRow
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND payment_id = ?", tenantID, paymentID).
		Order("created_at DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Refund, 0, len(rows))
	for _, r := range rows {
		out = append(out, rowToRefund(r))
	}
	return out, nil
}

func (s *PGStore) MarkRefunded(ctx context.Context, tenantID, outRefundNo, status, wxRefundID string, at time.Time) (bool, error) {
	changed := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row refundRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("out_refund_no = ? AND tenant_id = ?", outRefundNo, tenantID).First(&row).Error; err != nil {
			return err
		}
		if row.Status == "success" {
			return nil // terminal
		}
		if err := tx.Model(&refundRow{}).Where("out_refund_no = ?", outRefundNo).
			Updates(map[string]any{"status": status, "wx_refund_id": wxRefundID, "notified_at": at}).Error; err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

func rowToPayment(r paymentRow) Payment {
	return Payment{ID: r.ID, TenantID: r.TenantID, UserID: r.UserID, OutTradeNo: r.OutTradeNo,
		WxTransactionID: r.WxTransactionID, MerchantID: r.MerchantID, Source: r.Source,
		AmountCents: r.AmountCents, RefundedCents: r.RefundedCents, Status: r.Status,
		CreatedAt: r.CreatedAt, PaidAt: r.PaidAt}
}

func rowToRefund(r refundRow) Refund {
	return Refund{ID: r.ID, TenantID: r.TenantID, PaymentID: r.PaymentID, OrderID: r.OrderID,
		OutRefundNo: r.OutRefundNo, WxRefundID: r.WxRefundID, AmountCents: r.AmountCents,
		Status: r.Status, Reason: r.Reason, Operator: r.Operator, TraceID: r.TraceID,
		CreatedAt: r.CreatedAt, NotifiedAt: r.NotifiedAt}
}
