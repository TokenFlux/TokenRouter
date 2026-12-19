package site

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	settingvalues "github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/site/content"
)

// admin_settings.go reads stored site settings for administrator editing and
// normalizes submitted updates into values for a shared persistence batch.
// Administrator site settings combine legacy branding values with localized
// content, navigation JSON, and login agreements. Reads apply editor defaults
// for missing branding, agreement metadata, default locale, and pagination,
// while preparation normalizes agreement metadata and pagination choices before
// returning string values for one settings write.

// AdminSettings contains site display and login agreement settings.
type AdminSettings struct {
	APIBaseURL          string `json:"api_base_url"`           // advertised API base
	ContactInfo         string `json:"contact_info"`           // displayed contact details
	CustomEndpoints     string `json:"custom_endpoints"`       // configured endpoint JSON
	CustomMenuItems     string `json:"custom_menu_items"`      // configured menu JSON
	DocURL              string `json:"doc_url"`                // documentation link URL
	FooterLinks         string `json:"footer_links"`           // configured footer JSON
	FooterText          string `json:"footer_text"`            // additional footer text
	FrontendURL         string `json:"frontend_url"`           // deployment frontend address
	HideCcsImportButton bool   `json:"hide_ccs_import_button"` // hide import action
	HomeContent         string `json:"home_content"`           // homepage HTML or link
	HomeFeaturedModels  string `json:"home_featured_models"`   // featured model JSON
	// LoginAgreementDocuments carries normalized legal documents; reading and
	// marshaling replace missing, malformed, or wholly blank lists with the built-in agreement list.
	LoginAgreementDocuments []content.LoginAgreementDocument `json:"login_agreement_documents"` // configured legal documents
	LoginAgreementEnabled   bool                             `json:"login_agreement_enabled"`   // consent prompt switch
	// LoginAgreementMode selects consent presentation; reading and preparation trim
	// and lowercase the value, selecting the default mode for an unsupported setting.
	LoginAgreementMode string `json:"login_agreement_mode"` // consent presentation mode
	// LoginAgreementUpdatedAt labels the agreement revision; reading and preparation
	// trim it and substitute the built-in date when stored or submitted text is blank.
	LoginAgreementUpdatedAt     string `json:"login_agreement_updated_at"`    // agreement revision label
	PurchaseSubscriptionEnabled bool   `json:"purchase_subscription_enabled"` // subscription purchase switch
	PurchaseSubscriptionURL     string `json:"purchase_subscription_url"`     // subscription purchase destination
	SiteLogo                    string `json:"site_logo"`                     // branding image location
	// SiteShareImage is validated by SettingsParticipant when supplied. Its
	// derived descriptor is stored in that same batch, and empty input removes it.
	SiteShareImage string `json:"site_share_image"` // Saved cover image data URL.
	// SiteTexts carries per-field localization content; nil omits the grouped
	// setting from the prepared write map and leaves preparation to its caller.
	SiteTexts locale.TextUpdates `json:"site_texts"` // localized source content
	// DefaultLocale selects the default display language; ReadAdminSettings uses en
	// when stored text is empty, and PrepareAdminSettings writes nonempty values validated by SettingsParticipant.
	DefaultLocale string `json:"default_locale"` // default display language
	// SiteName and SiteSubtitle carry legacy source branding text; ReadAdminSettings
	// substitutes built-in defaults when stored values are empty, while localized edits live in SiteTexts.
	SiteName     string `json:"site_name"`     // legacy branding name
	SiteSubtitle string `json:"site_subtitle"` // legacy branding subtitle
	// TableDefaultPageSize and TablePageSizeOptions are normalized together when
	// reading or preparing storage. Out-of-range defaults and unusable option collections
	// select built-in values; valid options are deduplicated and sorted.
	TableDefaultPageSize int   `json:"table_default_page_size"` // default rows per page
	TablePageSizeOptions []int `json:"table_page_size_options"` // selectable page row counts
}

// PrepareAdminSettings returns normalized string values for the supplied site settings.
// settings is required and its agreement mode and date are updated in place.
// Non-nil SiteTexts and nonempty DefaultLocale add their keys; other fields
// produce values even when empty, so partial-update callers filter the result
// to the submitted fields before persistence.
func PrepareAdminSettings(settings *AdminSettings) (map[string]string, error) {
	updates := map[string]string{}
	if settings.SiteTexts != nil {
		raw, err := json.Marshal(settings.SiteTexts)
		if err != nil {
			return nil, err
		}
		updates[settingvalues.SettingKeySiteTexts] = string(raw)
	}
	if settings.DefaultLocale != "" {
		updates[SettingKeyDefaultLocale] = settings.DefaultLocale
	}
	updates[settingvalues.SettingKeyFrontendURL] = settings.FrontendURL
	settings.LoginAgreementMode = NormalizeLoginAgreementMode(settings.LoginAgreementMode)
	settings.LoginAgreementUpdatedAt = strings.TrimSpace(settings.LoginAgreementUpdatedAt)
	if settings.LoginAgreementUpdatedAt == "" {
		settings.LoginAgreementUpdatedAt = defaultLoginAgreementDate
	}
	loginAgreementDocumentsJSON, err := MarshalLoginAgreementDocuments(settings.LoginAgreementDocuments)
	if err != nil {
		return nil, err
	}
	updates[SettingKeyLoginAgreementEnabled] = strconv.FormatBool(settings.LoginAgreementEnabled)
	updates[SettingKeyLoginAgreementMode] = settings.LoginAgreementMode
	updates[SettingKeyLoginAgreementUpdatedAt] = settings.LoginAgreementUpdatedAt
	updates[SettingKeyLoginAgreementDocuments] = loginAgreementDocumentsJSON
	updates[settingvalues.SettingKeySiteName] = settings.SiteName
	updates[SettingKeySiteLogo] = settings.SiteLogo
	updates[SettingKeySiteSubtitle] = settings.SiteSubtitle
	updates[SettingKeyAPIBaseURL] = settings.APIBaseURL
	updates[SettingKeyContactInfo] = settings.ContactInfo
	updates[SettingKeyDocURL] = settings.DocURL
	updates[SettingKeyHomeContent] = settings.HomeContent
	updates[SettingKeyHideCcsImportButton] = strconv.FormatBool(settings.HideCcsImportButton)
	updates[SettingKeyPurchaseSubscriptionEnabled] = strconv.FormatBool(settings.PurchaseSubscriptionEnabled)
	updates[SettingKeyPurchaseSubscriptionURL] = strings.TrimSpace(settings.PurchaseSubscriptionURL)
	tableDefaultPageSize, tablePageSizeOptions := NormalizeTablePreferences(
		settings.TableDefaultPageSize,
		settings.TablePageSizeOptions,
	)
	updates[SettingKeyTableDefaultPageSize] = strconv.Itoa(tableDefaultPageSize)
	tablePageSizeOptionsJSON, err := json.Marshal(tablePageSizeOptions)
	if err != nil {
		return nil, fmt.Errorf("marshal table page size options: %w", err)
	}
	updates[SettingKeyTablePageSizeOptions] = string(tablePageSizeOptionsJSON)
	updates[SettingKeyCustomMenuItems] = settings.CustomMenuItems
	updates[SettingKeyCustomEndpoints] = settings.CustomEndpoints
	updates[SettingKeyFooterLinks] = settings.FooterLinks
	updates[SettingKeyFooterText] = strings.TrimSpace(settings.FooterText)
	updates[SettingKeyHomeFeaturedModels] = settings.HomeFeaturedModels
	return updates, nil
}

// ReadAdminSettings returns administrator display settings parsed from one stored-value map.
// Missing branding, agreement metadata, default locale, and invalid pagination
// values select their reader defaults. Raw navigation and frontend URL strings
// remain source values, while the subscription purchase URL is trimmed.
func ReadAdminSettings(settings map[string]string) *AdminSettings {
	loginAgreementDocuments := ParseLoginAgreementDocuments(settings[SettingKeyLoginAgreementDocuments])
	loginAgreementUpdatedAt := strings.TrimSpace(settings[SettingKeyLoginAgreementUpdatedAt])
	if loginAgreementUpdatedAt == "" {
		loginAgreementUpdatedAt = defaultLoginAgreementDate
	}
	result := &AdminSettings{}
	result.SiteTexts = ParseLocalizedTexts(settings)
	result.DefaultLocale = settings[SettingKeyDefaultLocale]
	if result.DefaultLocale == "" {
		result.DefaultLocale = "en"
	}
	result.FrontendURL = settings[settingvalues.SettingKeyFrontendURL]
	result.LoginAgreementEnabled = settings[SettingKeyLoginAgreementEnabled] == "true"
	result.LoginAgreementMode = NormalizeLoginAgreementMode(settings[SettingKeyLoginAgreementMode])
	result.LoginAgreementUpdatedAt = loginAgreementUpdatedAt
	result.LoginAgreementDocuments = loginAgreementDocuments
	result.SiteName = settingvalues.StringOrDefault(settings, settingvalues.SettingKeySiteName, settingvalues.DefaultSiteName)
	result.SiteLogo = settings[SettingKeySiteLogo]
	result.SiteShareImage = settings[SettingKeySiteShareImage]
	result.SiteSubtitle = settingvalues.StringOrDefault(settings, SettingKeySiteSubtitle, "Subscription to API Conversion Platform")
	result.APIBaseURL = settings[SettingKeyAPIBaseURL]
	result.ContactInfo = settings[SettingKeyContactInfo]
	result.DocURL = settings[SettingKeyDocURL]
	result.HomeContent = settings[SettingKeyHomeContent]
	result.HideCcsImportButton = settings[SettingKeyHideCcsImportButton] == "true"
	result.PurchaseSubscriptionEnabled = settings[SettingKeyPurchaseSubscriptionEnabled] == "true"
	result.PurchaseSubscriptionURL = strings.TrimSpace(settings[SettingKeyPurchaseSubscriptionURL])
	result.CustomMenuItems = settings[SettingKeyCustomMenuItems]
	result.CustomEndpoints = settings[SettingKeyCustomEndpoints]
	result.FooterLinks = settings[SettingKeyFooterLinks]
	result.FooterText = settings[SettingKeyFooterText]
	result.HomeFeaturedModels = settings[SettingKeyHomeFeaturedModels]
	result.TableDefaultPageSize, result.TablePageSizeOptions = ParseTablePreferences(
		settings[SettingKeyTableDefaultPageSize],
		settings[SettingKeyTablePageSizeOptions],
	)
	return result
}
