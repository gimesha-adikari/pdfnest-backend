package models

import (
	"time"
)

type DynamicToolItem struct {
	ID             uint   `gorm:"primaryKey;autoIncrement" json:"id"`
	Title          string `gorm:"type:varchar(255);not null;uniqueIndex" json:"title"`
	Description    string `gorm:"type:text;not null" json:"description"`
	Href           string `gorm:"type:varchar(255);not null;uniqueIndex" json:"href"`
	Category       string `gorm:"type:varchar(50);not null" json:"category"`
	KeywordsJson   string `gorm:"type:text;default:'[]'" json:"keywordsJson"`
	SeoTitle       string `gorm:"type:varchar(255)" json:"seoTitle"`
	SeoDescription string `gorm:"type:text" json:"seoDescription"`
	Intent         string `gorm:"type:text" json:"intent"`
	RelatedJson    string `gorm:"type:text;default:'[]'" json:"relatedJson"`
	FaqJson        string `gorm:"type:text;default:'[]'" json:"faqJson"`
	FeaturesJson   string `gorm:"type:text;default:'[]'" json:"featuresJson"`
	IsNew          bool   `gorm:"default:false" json:"isNew"`
	Accept         string `gorm:"type:varchar(255)" json:"accept"`
	Multiple       bool   `gorm:"default:false" json:"multiple"`
	// IconName is empty by default so the frontend can fall back to a
	// per-category icon. Existing rows keep whatever value they have.
	IconName string `gorm:"type:varchar(100)" json:"iconName"`
	// Badge is an optional short label (max 24 chars, enforced by the admin
	// payload validation). NULL or empty means no badge.
	Badge     *string   `gorm:"type:text" json:"badge"`
	SortOrder int       `gorm:"default:0" json:"sortOrder"`
	IsActive  bool      `gorm:"default:true" json:"isActive"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}
