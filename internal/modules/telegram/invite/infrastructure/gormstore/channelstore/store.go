package channelstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type revisionRow struct {
	ProductID uint64    `gorm:"primaryKey;autoIncrement:false"`
	SKUID     uint64    `gorm:"column:sku_id;primaryKey;autoIncrement:false"`
	Version   uint64    `gorm:"primaryKey;autoIncrement:false"`
	Channels  string    `gorm:"type:text;not null"`
	CreatedAt time.Time `gorm:"not null"`
}

func (revisionRow) TableName() string { return "telegram_channel_mapping_revisions" }

type Store struct {
	db        *gorm.DB
	inspector channelmap.Inspector
}

func New(db *gorm.DB, inspector channelmap.Inspector) *Store {
	return &Store{db: db, inspector: inspector}
}

func (s *Store) Migrate(ctx context.Context) error {
	return s.db.WithContext(ctx).AutoMigrate(&revisionRow{}, &activeRow{})
}

// Publish persists a verified immutable revision. The authenticated admin
// service must verify that the SKU belongs to the product and authorize the
// configuration change. Activation is deliberately a separate operation.
func (s *Store) Publish(ctx context.Context, m channelmap.Mapping) error {
	verified, err := channelmap.Verify(ctx, m, s.inspector)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(verified.Channels)
	if err != nil {
		return channelmap.ErrInvalid
	}
	row := revisionRow{ProductID: verified.ProductID, SKUID: verified.SKUID, Version: verified.Version, Channels: string(raw)}
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil || res.RowsAffected != 1 {
		return channelmap.ErrInvalid
	}
	return nil
}

// Load requires the exact revision recorded in a trusted order snapshot.
// Missing mappings fail closed rather than falling back to another SKU.
func (s *Store) Load(ctx context.Context, productID, skuID, version uint64) (channelmap.Mapping, error) {
	if productID == 0 || skuID == 0 || version == 0 {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	var row revisionRow
	if err := s.db.WithContext(ctx).Where("product_id = ? AND sku_id = ? AND version = ?", productID, skuID, version).Take(&row).Error; err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	var channels []channelmap.Channel
	if err := json.Unmarshal([]byte(row.Channels), &channels); err != nil {
		return channelmap.Mapping{}, channelmap.ErrInvalid
	}
	return channelmap.Validate(channelmap.Mapping{ProductID: row.ProductID, SKUID: row.SKUID, Version: row.Version, Channels: channels})
}
