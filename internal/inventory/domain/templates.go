package domain

import (
	"fmt"
	"strings"
)

// AlertsSummary holds actionable dashboard counts for GET /v1/alerts/summary.
type AlertsSummary struct {
	OutOfStockCount    int `json:"outOfStockCount"`
	LowStockCount      int `json:"lowStockCount"`
	ExpiredCount       int `json:"expiredCount"`
	Expiring30dCount   int `json:"expiring30dCount"`
	OpenIncidentsCount int `json:"openIncidentsCount"`
	PendingReviewCount int `json:"pendingReviewCount"`
}

// TemplateProfile enumerates supported starter catalog templates.
type TemplateProfile string

const (
	TemplateProfileGeneral       TemplateProfile = "general"
	TemplateProfileHardwareStore TemplateProfile = "hardware_store"
	TemplateProfileGrocery       TemplateProfile = "grocery"
	TemplateProfilePharmacy      TemplateProfile = "pharmacy"
	TemplateProfileSpareParts    TemplateProfile = "spare_parts"
)

// Valid reports whether p is a supported starter template profile.
func (p TemplateProfile) Valid() bool {
	switch p {
	case TemplateProfileGeneral, TemplateProfileHardwareStore, TemplateProfileGrocery,
		TemplateProfilePharmacy, TemplateProfileSpareParts:
		return true
	default:
		return false
	}
}

// ParseTemplateProfile validates and normalizes a starter template profile slug.
func ParseTemplateProfile(raw string) (TemplateProfile, error) {
	p := TemplateProfile(strings.ToLower(strings.TrimSpace(raw)))
	if !p.Valid() {
		return "", fmt.Errorf("%w: unsupported template profile %q", ErrValidation, raw)
	}
	return p, nil
}

// TemplateUOMSpec defines a default Multi-UOM conversion inside a starter template item.
type TemplateUOMSpec struct {
	UOMCode      string
	UOMLabel     string
	FactorToBase int
	UsageRole    UOMUsageRole
}

// TemplateItemSpec defines a starter catalog item seeded idempotently by template_item_code.
type TemplateItemSpec struct {
	TemplateItemCode string
	SKU              string
	Name             string
	ItemKind         ItemKind
	Category         string
	BaseUnit         BaseUnit
	MinStock         int
	ParLevel         int
	SafetyStockDays  int
	AssetStatus      *AssetStatus
	UOMs             []TemplateUOMSpec
}

// TemplateDefinition describes the default location and items for a starter template profile.
type TemplateDefinition struct {
	Profile         TemplateProfile
	DefaultLocation struct {
		Name         string
		Code         string
		LocationType LocationType
		LocationRole LocationRole
	}
	Items []TemplateItemSpec
}

// ApplyTemplateResult reports what a starter template application created or skipped.
type ApplyTemplateResult struct {
	Profile                TemplateProfile `json:"profile"`
	DefaultLocationCreated bool            `json:"defaultLocationCreated"`
	ItemsCreated           int             `json:"itemsCreated"`
	ItemsSkipped           int             `json:"itemsSkipped"`
	UOMsCreated            int             `json:"uomsCreated"`
	Locations              []Location      `json:"locations"`
	Items                  []ItemWithUOMs  `json:"items"`
}

func assetStatusPtr(s AssetStatus) *AssetStatus { return &s }

// StarterTemplate returns the canonical definition for profile.
func StarterTemplate(profile TemplateProfile) (TemplateDefinition, error) {
	if !profile.Valid() {
		return TemplateDefinition{}, fmt.Errorf("%w: unsupported template profile %q", ErrValidation, profile)
	}

	var def TemplateDefinition
	def.Profile = profile
	def.DefaultLocation.Name = "Almacén Principal"
	def.DefaultLocation.Code = "MAIN-01"
	def.DefaultLocation.LocationType = LocationTypeWarehouse
	def.DefaultLocation.LocationRole = LocationRolePickFace

	switch profile {
	case TemplateProfileGeneral:
		def.Items = []TemplateItemSpec{
			{
				TemplateItemCode: "general.gloves_nitrile",
				SKU:              "GEN-001",
				Name:             "Guantes de nitrilo (caja)",
				ItemKind:         ItemKindConsumable,
				Category:         "EPP",
				BaseUnit:         BaseUnitBox,
				MinStock:         5,
				ParLevel:         20,
				SafetyStockDays:  5,
				UOMs: []TemplateUOMSpec{
					{UOMCode: "CASE10", UOMLabel: "Bulto x10 cajas", FactorToBase: 10, UsageRole: UOMUsageRolePurchase},
				},
			},
			{
				TemplateItemCode: "general.shipping_tape",
				SKU:              "GEN-002",
				Name:             "Cinta de embalaje 48mm",
				ItemKind:         ItemKindConsumable,
				Category:         "Embalaje",
				BaseUnit:         BaseUnitRoll,
				MinStock:         10,
				ParLevel:         36,
				SafetyStockDays:  7,
			},
			{
				TemplateItemCode: "general.hand_scanner",
				SKU:              "GEN-003",
				Name:             "Lector de código de barras portátil",
				ItemKind:         ItemKindReusableAsset,
				Category:         "Equipos",
				BaseUnit:         BaseUnitUnit,
				MinStock:         1,
				ParLevel:         2,
				SafetyStockDays:  0,
				AssetStatus:      assetStatusPtr(AssetStatusOperational),
			},
		}

	case TemplateProfileHardwareStore:
		def.DefaultLocation.Name = "Estantería Ferretería A1"
		def.Items = []TemplateItemSpec{
			{
				TemplateItemCode: "hardware_store.screw_hex_m8",
				SKU:              "HDW-001",
				Name:             "Tornillo hexagonal M8x40",
				ItemKind:         ItemKindConsumable,
				Category:         "Tornillería",
				BaseUnit:         BaseUnitBox,
				MinStock:         8,
				ParLevel:         30,
				SafetyStockDays:  7,
				UOMs: []TemplateUOMSpec{
					{UOMCode: "MASTER12", UOMLabel: "Caja máster x12", FactorToBase: 12, UsageRole: UOMUsageRolePurchase},
				},
			},
			{
				TemplateItemCode: "hardware_store.epoxy_adhesive",
				SKU:              "HDW-002",
				Name:             "Adhesivo epóxico bicomponente",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Químicos",
				BaseUnit:         BaseUnitPack,
				MinStock:         4,
				ParLevel:         15,
				SafetyStockDays:  10,
			},
			{
				TemplateItemCode: "hardware_store.cordless_drill",
				SKU:              "HDW-003",
				Name:             "Taladro percutor inalámbrico 20V",
				ItemKind:         ItemKindReusableAsset,
				Category:         "Herramientas",
				BaseUnit:         BaseUnitUnit,
				MinStock:         1,
				ParLevel:         3,
				SafetyStockDays:  0,
				AssetStatus:      assetStatusPtr(AssetStatusOperational),
			},
		}

	case TemplateProfileGrocery:
		def.DefaultLocation.Name = "Despensa Principal"
		def.Items = []TemplateItemSpec{
			{
				TemplateItemCode: "grocery.whole_milk_1l",
				SKU:              "GRO-001",
				Name:             "Leche entera UHT 1L",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Lácteos",
				BaseUnit:         BaseUnitBottle,
				MinStock:         12,
				ParLevel:         48,
				SafetyStockDays:  3,
				UOMs: []TemplateUOMSpec{
					{UOMCode: "PACK12", UOMLabel: "Pack x12", FactorToBase: 12, UsageRole: UOMUsageRolePurchase},
				},
			},
			{
				TemplateItemCode: "grocery.olive_oil_500",
				SKU:              "GRO-002",
				Name:             "Aceite de oliva extra virgen 500ml",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Aceites",
				BaseUnit:         BaseUnitBottle,
				MinStock:         6,
				ParLevel:         24,
				SafetyStockDays:  5,
			},
			{
				TemplateItemCode: "grocery.kraft_bags",
				SKU:              "GRO-003",
				Name:             "Bolsas kraft con asa",
				ItemKind:         ItemKindConsumable,
				Category:         "Empaque",
				BaseUnit:         BaseUnitPack,
				MinStock:         5,
				ParLevel:         20,
				SafetyStockDays:  7,
			},
		}

	case TemplateProfilePharmacy:
		def.DefaultLocation.Name = "Dispensario Central"
		def.Items = []TemplateItemSpec{
			{
				TemplateItemCode: "pharmacy.amoxicillin_500",
				SKU:              "PHM-001",
				Name:             "Amoxicilina 500mg",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Antibióticos",
				BaseUnit:         BaseUnitBox,
				MinStock:         10,
				ParLevel:         40,
				SafetyStockDays:  7,
				UOMs: []TemplateUOMSpec{
					{UOMCode: "CARTON20", UOMLabel: "Cartón x20 cajas", FactorToBase: 20, UsageRole: UOMUsageRolePurchase},
				},
			},
			{
				TemplateItemCode: "pharmacy.saline_500ml",
				SKU:              "PHM-002",
				Name:             "Solución salina 0.9% 500ml",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Soluciones",
				BaseUnit:         BaseUnitBottle,
				MinStock:         15,
				ParLevel:         60,
				SafetyStockDays:  5,
			},
			{
				TemplateItemCode: "pharmacy.gauze_sterile",
				SKU:              "PHM-003",
				Name:             "Gasa estéril 10x10cm",
				ItemKind:         ItemKindExpirableConsumable,
				Category:         "Curación",
				BaseUnit:         BaseUnitPack,
				MinStock:         10,
				ParLevel:         30,
				SafetyStockDays:  5,
			},
		}

	case TemplateProfileSpareParts:
		def.DefaultLocation.Name = "Anaquel Repuestos A1"
		def.Items = []TemplateItemSpec{
			{
				TemplateItemCode: "spare_parts.bearing_6204",
				SKU:              "SPR-001",
				Name:             "Rodamiento rígido de bolas 6204-2RS",
				ItemKind:         ItemKindConsumable,
				Category:         "Rodamientos",
				BaseUnit:         BaseUnitUnit,
				MinStock:         6,
				ParLevel:         24,
				SafetyStockDays:  10,
				UOMs: []TemplateUOMSpec{
					{UOMCode: "BOX10", UOMLabel: "Caja x10", FactorToBase: 10, UsageRole: UOMUsageRolePurchase},
				},
			},
			{
				TemplateItemCode: "spare_parts.oil_filter_hd",
				SKU:              "SPR-002",
				Name:             "Filtro de aceite industrial",
				ItemKind:         ItemKindConsumable,
				Category:         "Filtros",
				BaseUnit:         BaseUnitUnit,
				MinStock:         4,
				ParLevel:         16,
				SafetyStockDays:  7,
			},
			{
				TemplateItemCode: "spare_parts.torque_wrench",
				SKU:              "SPR-003",
				Name:             "Torquímetro calibrado 1/2\"",
				ItemKind:         ItemKindReusableAsset,
				Category:         "Metrología",
				BaseUnit:         BaseUnitUnit,
				MinStock:         1,
				ParLevel:         2,
				SafetyStockDays:  0,
				AssetStatus:      assetStatusPtr(AssetStatusOperational),
			},
		}
	}

	return def, nil
}
