package channelstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type activeRow struct {
	ProductID uint64 `gorm:"primaryKey;autoIncrement:false"`
	SKUID     uint64 `gorm:"column:sku_id;primaryKey;autoIncrement:false"`
	Version   uint64 `gorm:"not null"`
	UpdatedAt time.Time
}

func (activeRow) TableName() string { return "telegram_channel_mapping_active" }

// lockCatalog verifies the exact local product/SKU pair against the actual
// catalog schema. Draft products may be configured, but deleted or mapped
// upstream products cannot use this local delivery configuration.
func lockCatalog(tx *gorm.DB, productID, skuID uint64) error {
	var product struct{ ID uint64 }
	if err := tx.Table("products").Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND deleted_at IS NULL AND is_mapped = ?", productID, false).Take(&product).Error; err != nil {
		return channelmap.ErrInvalid
	}
	var sku struct{ ID uint64 }
	if err := tx.Table("product_skus").Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("id = ? AND product_id = ? AND deleted_at IS NULL", skuID, productID).Take(&sku).Error; err != nil {
		return channelmap.ErrInvalid
	}
	return nil
}

// Configure verifies permissions before taking DB locks and publishes a
// new immutable revision plus current pointer in one transaction. The
// expected version prevents lost administrator updates. A current mapping
// alone does not authorize sales, payment settlement, or delivery.
func (s *Store) Configure(ctx context.Context, productID, skuID, expected uint64, channels []channelmap.Channel) (channelmap.Mapping, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil ||
		productID == 0 || skuID == 0 || expected >= (1<<52)-1 {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	m, err := channelmap.Verify(ctx, channelmap.Mapping{
		ProductID: productID, SKUID: skuID, Version: expected + 1, Channels: channels,
	}, s.inspector)
	if err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	raw, err := json.Marshal(m.Channels)
	if err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockCatalog(tx, productID, skuID); err != nil {
			return err
		}
		var current activeRow
		read := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("product_id = ? AND sku_id = ?", productID, skuID).Take(&current)
		if expected == 0 {
			if read.Error != gorm.ErrRecordNotFound {
				return channelmap.ErrInvalid
			}
		} else if read.Error != nil || current.Version != expected {
			return channelmap.ErrInvalid
		}
		revision := revisionRow{ProductID: productID, SKUID: skuID, Version: m.Version, Channels: string(raw)}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&revision)
		if res.Error != nil || res.RowsAffected != 1 {
			return channelmap.ErrInvalid
		}
		if expected == 0 {
			res = tx.Clauses(clause.OnConflict{DoNothing: true}).
				Create(&activeRow{ProductID: productID, SKUID: skuID, Version: m.Version})
		} else {
			res = tx.Model(&activeRow{}).Where("product_id = ? AND sku_id = ? AND version = ?", productID, skuID, expected).
				Update("version", m.Version)
		}
		if res.Error != nil || res.RowsAffected != 1 {
			return channelmap.ErrInvalid
		}
		return nil
	})
	if err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	return m, nil
}

// Current returns zero mapping only when an existing catalog pair has no
// configured pointer. Missing/corrupt revisions or database errors fail closed.
func (s *Store) Current(ctx context.Context, productID, skuID uint64) (channelmap.Mapping, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || productID == 0 || skuID == 0 {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	var result channelmap.Mapping
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockCatalog(tx, productID, skuID); err != nil {
			return err
		}
		var current activeRow
		err := tx.Where("product_id = ? AND sku_id = ?", productID, skuID).Take(&current).Error
		if err == gorm.ErrRecordNotFound {
			return nil
		}
		if err != nil {
			return channelmap.ErrInvalid
		}
		result, err = New(tx, s.inspector).Load(ctx, productID, skuID, current.Version)
		return err
	})
	if err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	return result, nil
}

// SnapshotRevision reads the current pointer in the caller's order
// transaction. A missing pointer is a valid absence; a corrupt revision
// must abort checkout. Configuration changes do not rewrite old orders.
func (s *Store) SnapshotRevision(ctx context.Context, productID, skuID uint64) (*uint64, error) {
	if s == nil || s.db == nil || ctx == nil || ctx.Err() != nil || productID == 0 || skuID == 0 {
		return nil, channelmap.ErrInvalid
	}
	var pointer activeRow
	// The referenced revision is immutable. A consistent pointer read is
	// sufficient and avoids acquiring a channel lock before inventory locks.
	err := s.db.WithContext(ctx).Where("product_id = ? AND sku_id = ?", productID, skuID).Take(&pointer).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, channelmap.ErrInvalid
	}
	m, err := s.Load(ctx, productID, skuID, pointer.Version)
	if err != nil {
		return nil, err
	}
	version := m.Version
	return &version, nil
}
