package models

import (
	"time"

	"gorm.io/gorm"
)

type HomePageContent struct {
	ID uint `gorm:"primaryKey" json:"id"`
	// Badges & Hero Main Copy Loops
	HeroBadgeGuest        string `gorm:"type:varchar(255);not null" json:"heroBadgeGuest"`
	HeroBadgeFree         string `gorm:"type:varchar(255);not null" json:"heroBadgeFree"`
	HeroBadgePlus         string `gorm:"type:varchar(255);not null" json:"heroBadgePlus"`
	HeroBadgePro          string `gorm:"type:varchar(255);not null" json:"heroBadgePro"`
	HeroWelcomeBack       string `gorm:"type:varchar(255);not null" json:"heroWelcomeBack"`
	HeroTitleGuest        string `gorm:"type:varchar(255);not null" json:"heroTitleGuest"`
	HeroTitlePlus         string `gorm:"type:varchar(255);not null" json:"heroTitlePlus"`
	HeroTitlePro          string `gorm:"type:varchar(255);not null" json:"heroTitlePro"`
	HeroSubtitleGuest     string `gorm:"type:text;not null" json:"heroSubtitleGuest"`
	HeroSubtitleGuestBold string `gorm:"type:varchar(255);not null" json:"heroSubtitleGuestBold"`

	// Interactive Subscription Badges Sub-States
	AuthBannerProAccess  string `gorm:"type:text;not null" json:"authBannerProAccess"`
	AuthBannerFreeUsage  string `gorm:"type:text;not null" json:"authBannerFreeUsage"`
	AuthBannerFreeAction string `gorm:"type:varchar(255);not null" json:"authBannerFreeAction"`

	// 3 Column Value Props Grid Section
	Feature1Title       string `gorm:"type:varchar(255);not null" json:"feature1Title"`
	Feature1Description string `gorm:"type:text;not null" json:"feature1Description"`
	Feature2Title       string `gorm:"type:varchar(255);not null" json:"feature2Title"`
	Feature2Description string `gorm:"type:text;not null" json:"feature2Description"`
	Feature3Title       string `gorm:"type:varchar(255);not null" json:"feature3Title"`
	Feature3Description string `gorm:"type:text;not null" json:"feature3Description"`

	// Search Matrices Variables
	SearchPlaceholder      string `gorm:"type:varchar(255);not null" json:"searchPlaceholder"`
	SearchScopeSuffix      string `gorm:"type:varchar(255);not null" json:"searchScopeSuffix"`
	SearchEmptyTitle       string `gorm:"type:varchar(255);not null" json:"searchEmptyTitle"`
	SearchEmptyDescription string `gorm:"type:varchar(255);not null" json:"searchEmptyDescription"`

	// Promoted Tool Block Card
	PopularToolTitle       string `gorm:"type:varchar(255);not null" json:"popularToolTitle"`
	PopularToolDescription string `gorm:"type:text;not null" json:"popularToolDescription"`
	PopularToolAction      string `gorm:"type:varchar(255);not null" json:"popularToolAction"`

	// Category Headers
	CategoryOrganizeTitle string `gorm:"type:varchar(255);not null" json:"categoryOrganizeTitle"`
	CategoryOrganizeDesc  string `gorm:"type:text;not null" json:"categoryOrganizeDesc"`

	CategoryEditingTitle string `gorm:"type:varchar(255);not null" json:"categoryEditingTitle"`
	CategoryEditingDesc  string `gorm:"type:text;not null" json:"categoryEditingDesc"`

	CategoryConvertTitle string `gorm:"type:varchar(255);not null" json:"categoryConvertTitle"`
	CategoryConvertDesc  string `gorm:"type:text;not null" json:"categoryConvertDesc"`

	CategoryCreateTitle string `gorm:"type:varchar(255);not null" json:"categoryCreateTitle"`
	CategoryCreateDesc  string `gorm:"type:text;not null" json:"categoryCreateDesc"`

	CategorySecurityTitle string `gorm:"type:varchar(255);not null" json:"categorySecurityTitle"`
	CategorySecurityDesc  string `gorm:"type:text;not null" json:"categorySecurityDesc"`

	CategoryOptimizeTitle string `gorm:"type:varchar(255);not null" json:"categoryOptimizeTitle"`
	CategoryOptimizeDesc  string `gorm:"type:text;not null" json:"categoryOptimizeDesc"`

	CategoryStudioTitle string `gorm:"type:varchar(255);not null" json:"categoryStudioTitle"`
	CategoryStudioDesc  string `gorm:"type:text;not null" json:"categoryStudioDesc"`

	UpdatedAt time.Time `json:"updatedAt"`
}

type SubscribePageContent struct {
	ID                uint   `gorm:"primaryKey" json:"id"`
	HeroBadge         string `gorm:"type:varchar(255);not null" json:"heroBadge"`
	HeroTitle         string `gorm:"type:varchar(255);not null" json:"heroTitle"`
	HeroTitleGradient string `gorm:"type:varchar(255);not null" json:"heroTitleGradient"`
	HeroSubtitle      string `gorm:"type:text;not null" json:"heroSubtitle"`

	// Features Section
	PremiumSectionTitle string `gorm:"type:varchar(255)" json:"premiumSectionTitle"`
	StudioTitle         string `gorm:"type:varchar(255)" json:"studioTitle"`
	StudioDescription   string `gorm:"type:text" json:"studioDescription"`
	StudioBulletPoints  string `gorm:"type:text" json:"studioBulletPoints"`
	CanvasTitle         string `gorm:"type:varchar(255)" json:"canvasTitle"`
	CanvasDescription   string `gorm:"type:text" json:"canvasDescription"`
	CanvasBulletPoints  string `gorm:"type:text" json:"canvasBulletPoints"`
	SpeedTitle          string `gorm:"type:varchar(255)" json:"speedTitle"`
	SpeedDescription    string `gorm:"type:text" json:"speedDescription"`
	SpeedBulletPoints   string `gorm:"type:text" json:"speedBulletPoints"`

	// Pricing Info
	FreeTitle        string `gorm:"type:varchar(255)" json:"freeTitle"`
	FreePrice        string `gorm:"type:varchar(50)" json:"freePrice"`
	FreeSubtitle     string `gorm:"type:varchar(255)" json:"freeSubtitle"`
	FreeBulletPoints string `gorm:"type:text" json:"freeBulletPoints"`

	PlusTitle        string `gorm:"type:varchar(255)" json:"plusTitle"`
	PlusMonthlyPrice string `gorm:"type:varchar(50);not null" json:"plusMonthlyPrice"`
	PlusYearlyPrice  string `gorm:"type:varchar(50);not null" json:"plusYearlyPrice"`
	PlusSubtitle     string `gorm:"type:varchar(255)" json:"plusSubtitle"`
	PlusBulletPoints string `gorm:"type:text" json:"plusBulletPoints"`

	ProTitle        string `gorm:"type:varchar(255)" json:"proTitle"`
	ProMonthlyPrice string `gorm:"type:varchar(50);not null" json:"proMonthlyPrice"`
	ProYearlyPrice  string `gorm:"type:varchar(50);not null" json:"proYearlyPrice"`
	ProSubtitle     string `gorm:"type:varchar(255)" json:"proSubtitle"`
	ProBulletPoints string `gorm:"type:text" json:"proBulletPoints"`

	TrialText string `gorm:"type:varchar(255)" json:"trialText"`

	// Security section at bottom
	SecurityTitle    string `gorm:"type:varchar(255)" json:"securityTitle"`
	SecuritySubtitle string `gorm:"type:text" json:"securitySubtitle"`
	SecurityTags     string `gorm:"type:text" json:"securityTags"`

	// Bottom dynamic states text mapping
	CtaGuestTitle   string `gorm:"type:text" json:"ctaGuestTitle"`
	CtaFreeTitle    string `gorm:"type:text" json:"ctaFreeTitle"`
	CtaFreeSubtitle string `gorm:"type:text" json:"ctaFreeSubtitle"`
	CtaPlusTitle    string `gorm:"type:text" json:"ctaPlusTitle"`
	CtaPlusSubtitle string `gorm:"type:text" json:"ctaPlusSubtitle"`
	CtaProTitle     string `gorm:"type:text" json:"ctaProTitle"`
	CtaProSubtitle  string `gorm:"type:text" json:"ctaProSubtitle"`

	FaqsJSON  string    `gorm:"type:text;not null" json:"faqsJson"`
	UpdatedAt time.Time `json:"updatedAt"`
}

var subscribePageContentAllowedFields = map[string]struct{}{
	"heroBadge":           {},
	"heroTitle":           {},
	"heroTitleGradient":   {},
	"heroSubtitle":        {},
	"premiumSectionTitle": {},
	"studioTitle":         {},
	"studioDescription":   {},
	"studioBulletPoints":  {},
	"canvasTitle":         {},
	"canvasDescription":   {},
	"canvasBulletPoints":  {},
	"speedTitle":          {},
	"speedDescription":    {},
	"speedBulletPoints":   {},
	"freeTitle":           {},
	"freePrice":           {},
	"freeSubtitle":        {},
	"freeBulletPoints":    {},
	"plusTitle":           {},
	"plusMonthlyPrice":    {},
	"plusYearlyPrice":     {},
	"plusSubtitle":        {},
	"plusBulletPoints":    {},
	"proTitle":            {},
	"proMonthlyPrice":     {},
	"proYearlyPrice":      {},
	"proSubtitle":         {},
	"proBulletPoints":     {},
	"trialText":           {},
	"securityTitle":       {},
	"securitySubtitle":    {},
	"securityTags":        {},
	"ctaGuestTitle":       {},
	"ctaFreeTitle":        {},
	"ctaFreeSubtitle":     {},
	"ctaPlusTitle":        {},
	"ctaPlusSubtitle":     {},
	"ctaProTitle":         {},
	"ctaProSubtitle":      {},
	"faqsJson":            {},
}

// FilterUpdatePayload strips any non-whitelisted keys from an incoming payload
// before the model is updated. This prevents arbitrary or legacy fields from
// being persisted into the singleton subscribe-page content record.
func (SubscribePageContent) FilterUpdatePayload(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return map[string]interface{}{}
	}

	out := make(map[string]interface{}, len(subscribePageContentAllowedFields))
	for key, value := range src {
		if _, ok := subscribePageContentAllowedFields[key]; ok {
			out[key] = value
		}
	}
	// UpdatedAt is managed by GORM; adding it here would produce a duplicate
	// "updated_at" assignment and a 500 from PostgreSQL.
	return out
}

// ResetExistingData clears any previously persisted subscribe-page content so the
// app can fully reseed it on the next startup.
func (SubscribePageContent) ResetExistingData(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	return db.Where("1 = 1").Delete(&SubscribePageContent{}).Error
}
