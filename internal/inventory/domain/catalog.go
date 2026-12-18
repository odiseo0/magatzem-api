package domain

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxNameBytes        = 200
	MaxCategoryBytes    = 120
	MaxCodeBytes        = 64
	MaxQRTokenBytes     = 128
	MaxRFIDEPCBytes     = 128
	MaxPhoneCodeBytes   = 16
	MaxPhoneBytes       = 40
	MaxEmailBytes       = 320
	MaxNotesBytes       = 2000
	MaxReasonBytes      = 500
	MaxUOMCodeBytes     = 32
	MaxUOMLabelBytes    = 120
	MaxBarcodeBytes     = 128
	MaxLocationDepth    = 64
	maxMoneyMinorUnits  = int64(999_999_999_999)
	maxCoordMinorUnits  = int64(99_999_999)
	maxDecimalIntDigits = 10
	maxCoordIntDigits   = 6
)

var (
	ErrValidation                        = errors.New("validation error")
	ErrNotFound                          = errors.New("not found")
	ErrVersionConflict                   = errors.New("version conflict")
	ErrInsufficientStock                 = errors.New("insufficient stock")
	ErrExpiredBatchBlocked               = errors.New("expired batch blocked")
	ErrQuarantinedBatchBlocked           = errors.New("quarantined batch blocked")
	ErrBatchRequiredPositiveAdjustment   = errors.New("batch required for positive adjustment")
	ErrDuplicateEPC                      = errors.New("duplicate epc")
)

// RuleError represents a domain validation or uniqueness violation with an optional field name.
type RuleError struct {
	Field         string
	Message       string
	Unprocessable bool
}

func (e *RuleError) Error() string {
	return e.Message
}

func (e *RuleError) Unwrap() error {
	return ErrValidation
}

// InsufficientStockError carries stock availability details for 409 INSUFFICIENT_STOCK responses.
type InsufficientStockError struct {
	ItemID         *uuid.UUID
	LocationID     *uuid.UUID
	AvailableQty   int
	RequestedDelta int
}

func (e *InsufficientStockError) Error() string {
	return fmt.Sprintf("%s: available=%d requestedDelta=%d", ErrInsufficientStock.Error(), e.AvailableQty, e.RequestedDelta)
}

func (e *InsufficientStockError) Unwrap() error {
	return ErrInsufficientStock
}

// Optional tracks whether a patch field was explicitly provided in an update payload.
type Optional[T any] struct {
	Set   bool
	Value *T
}

// IsValidUUIDv7 reports whether id is a valid RFC 9562 UUID version 7.
func IsValidUUIDv7(id uuid.UUID) bool {
	return id != uuid.Nil && id.Version() == 7 && id.Variant() == uuid.RFC4122
}

// SanitizeText verifies valid UTF-8 with no NUL bytes and trims surrounding whitespace.
func SanitizeText(raw string) (string, error) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("%w: text contains invalid UTF-8 or NUL byte", ErrValidation)
	}
	return strings.TrimSpace(raw), nil
}

// RecordStatus represents an active/inactive lifecycle state.
type RecordStatus string

const (
	StatusActive   RecordStatus = "active"
	StatusInactive RecordStatus = "inactive"
)

func (s RecordStatus) Valid() bool {
	return s == StatusActive || s == StatusInactive
}

// ItemKind classifies inventory items to drive adaptive validation and Kardex/FEFO behavior.
type ItemKind string

const (
	ItemKindConsumable          ItemKind = "consumable"
	ItemKindExpirableConsumable ItemKind = "expirable_consumable"
	ItemKindReusableAsset       ItemKind = "reusable_asset"
)

func (k ItemKind) Valid() bool {
	switch k {
	case ItemKindConsumable, ItemKindExpirableConsumable, ItemKindReusableAsset:
		return true
	default:
		return false
	}
}

// BaseUnit enumerates supported base counting units.
type BaseUnit string

const (
	BaseUnitUnit   BaseUnit = "unit"
	BaseUnitBox    BaseUnit = "box"
	BaseUnitPack   BaseUnit = "pack"
	BaseUnitBottle BaseUnit = "bottle"
	BaseUnitRoll   BaseUnit = "roll"
	BaseUnitSet    BaseUnit = "set"
	BaseUnitKit    BaseUnit = "kit"
	BaseUnitTray   BaseUnit = "tray"
)

func (u BaseUnit) Valid() bool {
	switch u {
	case BaseUnitUnit, BaseUnitBox, BaseUnitPack, BaseUnitBottle,
		BaseUnitRoll, BaseUnitSet, BaseUnitKit, BaseUnitTray:
		return true
	default:
		return false
	}
}

// AssetStatus tracks operational status for reusable_asset items.
type AssetStatus string

const (
	AssetStatusOperational     AssetStatus = "operational"
	AssetStatusMaintenance     AssetStatus = "maintenance"
	AssetStatusDamaged         AssetStatus = "damaged"
	AssetStatusRetired         AssetStatus = "retired"
	AssetStatusInSterilization AssetStatus = "in_sterilization"
)

func (s AssetStatus) Valid() bool {
	switch s {
	case AssetStatusOperational, AssetStatusMaintenance, AssetStatusDamaged,
		AssetStatusRetired, AssetStatusInSterilization:
		return true
	default:
		return false
	}
}

// UOMUsageRole describes the operational role of a secondary UOM conversion.
type UOMUsageRole string

const (
	UOMUsageRolePurchase UOMUsageRole = "purchase"
	UOMUsageRoleStorage  UOMUsageRole = "storage"
	UOMUsageRoleDispatch UOMUsageRole = "dispatch"
)

func (r UOMUsageRole) Valid() bool {
	switch r {
	case UOMUsageRolePurchase, UOMUsageRoleStorage, UOMUsageRoleDispatch:
		return true
	default:
		return false
	}
}

// LocationType represents the spatial hierarchy level of a warehouse location.
type LocationType string

const (
	LocationTypeWarehouse LocationType = "warehouse"
	LocationTypeZone      LocationType = "zone"
	LocationTypeAisle     LocationType = "aisle"
	LocationTypeRack      LocationType = "rack"
	LocationTypeBin       LocationType = "bin"
)

func (t LocationType) Valid() bool {
	switch t {
	case LocationTypeWarehouse, LocationTypeZone, LocationTypeAisle, LocationTypeRack, LocationTypeBin:
		return true
	default:
		return false
	}
}

// LocationRole represents the operational role of a storage location.
type LocationRole string

const (
	LocationRolePickFace   LocationRole = "pick_face"
	LocationRoleReserve    LocationRole = "reserve"
	LocationRoleDock       LocationRole = "dock"
	LocationRoleQuarantine LocationRole = "quarantine"
	LocationRoleTransit    LocationRole = "transit"
)

func (r LocationRole) Valid() bool {
	switch r {
	case LocationRolePickFace, LocationRoleReserve, LocationRoleDock, LocationRoleQuarantine, LocationRoleTransit:
		return true
	default:
		return false
	}
}

// Money represents an exact non-negative NUMERIC(12,2) amount paired with an ISO-4217 currency code.
type Money struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// ParseDecimalAmount strictly validates a non-negative NUMERIC(12,2) decimal string without float64.
func ParseDecimalAmount(raw string) (string, int64, error) {
	s, err := SanitizeText(raw)
	if err != nil {
		return "", 0, err
	}
	dot := strings.IndexByte(s, '.')
	if dot <= 0 || dot != strings.LastIndexByte(s, '.') {
		return "", 0, fmt.Errorf("%w: monetary amount must use exact 2-decimal format (e.g. 12.50)", ErrValidation)
	}
	intPart := s[:dot]
	fracPart := s[dot+1:]
	if len(intPart) > maxDecimalIntDigits || len(fracPart) != 2 {
		return "", 0, fmt.Errorf("%w: monetary amount must have 1..10 integer digits and exactly 2 decimal digits", ErrValidation)
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return "", 0, fmt.Errorf("%w: monetary amount cannot have leading zeros", ErrValidation)
	}
	whole, ok := parseASCIIDigits(intPart)
	if !ok {
		return "", 0, fmt.Errorf("%w: monetary amount must contain ASCII digits only", ErrValidation)
	}
	frac, ok := parseASCIIDigits(fracPart)
	if !ok {
		return "", 0, fmt.Errorf("%w: monetary amount fractional part must contain ASCII digits only", ErrValidation)
	}
	minor := whole*100 + frac
	return s, minor, nil
}

// FormatMinorUnits formats non-negative minor units (cents) as an exact NUMERIC(12,2) string.
func FormatMinorUnits(minorUnits int64) (string, error) {
	if minorUnits < 0 || minorUnits > maxMoneyMinorUnits {
		return "", fmt.Errorf("%w: monetary minor units out of NUMERIC(12,2) range", ErrValidation)
	}
	return fmt.Sprintf("%d.%02d", minorUnits/100, minorUnits%100), nil
}

// ValidateCurrency verifies that raw is a 3-letter uppercase ASCII ISO-4217 currency code.
func ValidateCurrency(raw string) (string, error) {
	c, err := SanitizeText(raw)
	if err != nil {
		return "", err
	}
	if len(c) != 3 {
		return "", fmt.Errorf("%w: currency must be a 3-letter uppercase ISO-4217 code", ErrValidation)
	}
	for i := 0; i < 3; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return "", fmt.Errorf("%w: currency must be a 3-letter uppercase ISO-4217 code", ErrValidation)
		}
	}
	return c, nil
}

// ParseMoney validates an amount and ISO-4217 currency pair into a canonical Money value.
func ParseMoney(amount, currency string) (Money, error) {
	canonAmount, _, err := ParseDecimalAmount(amount)
	if err != nil {
		return Money{}, err
	}
	canonCurrency, err := ValidateCurrency(currency)
	if err != nil {
		return Money{}, err
	}
	return Money{Amount: canonAmount, Currency: canonCurrency}, nil
}

// Validate verifies that both Amount and Currency satisfy Money invariants.
func (m Money) Validate() error {
	if _, _, err := ParseDecimalAmount(m.Amount); err != nil {
		return err
	}
	if _, err := ValidateCurrency(m.Currency); err != nil {
		return err
	}
	return nil
}

// MinorUnits validates m and returns the exact integer minor units (e.g. cents).
func (m Money) MinorUnits() (int64, error) {
	if _, err := ValidateCurrency(m.Currency); err != nil {
		return 0, err
	}
	_, minor, err := ParseDecimalAmount(m.Amount)
	return minor, err
}

// IsZero reports whether m is valid and equals 0.00.
func (m Money) IsZero() bool {
	minor, err := m.MinorUnits()
	return err == nil && minor == 0
}

// IsPositive reports whether m is valid and strictly greater than 0.00.
func (m Money) IsPositive() bool {
	minor, err := m.MinorUnits()
	return err == nil && minor > 0
}

// ValidateMoneyCurrencyPair enforces PostgreSQL ck_mag_items_money_curr coherence without mutating caller pointers:
// either all amounts and currency are nil, or at least one amount is set with a valid currency.
func ValidateMoneyCurrencyPair(amounts []*string, currency *string) error {
	anyAmount := false
	for _, a := range amounts {
		if a == nil {
			continue
		}
		anyAmount = true
		if _, _, err := ParseDecimalAmount(*a); err != nil {
			return err
		}
	}
	if !anyAmount {
		if currency != nil {
			return fmt.Errorf("%w: currency cannot be set without at least one monetary amount", ErrValidation)
		}
		return nil
	}
	if currency == nil {
		return fmt.Errorf("%w: currency is required when any monetary amount is set", ErrValidation)
	}
	if _, err := ValidateCurrency(*currency); err != nil {
		return err
	}
	return nil
}

// ParseCoordinate validates a NUMERIC(8,2) map coordinate string and normalizes it to 2 decimals.
func ParseCoordinate(raw string) (string, error) {
	s, err := SanitizeText(raw)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", fmt.Errorf("%w: coordinate must not be empty", ErrValidation)
	}
	neg := false
	if s[0] == '-' {
		neg = true
		s = s[1:]
	}
	if s == "" {
		return "", fmt.Errorf("%w: coordinate is invalid", ErrValidation)
	}
	intPart := s
	fracPart := ""
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		if dot == 0 || dot != strings.LastIndexByte(s, '.') {
			return "", fmt.Errorf("%w: coordinate has invalid decimal syntax", ErrValidation)
		}
		intPart = s[:dot]
		fracPart = s[dot+1:]
		if len(fracPart) == 0 || len(fracPart) > 2 {
			return "", fmt.Errorf("%w: coordinate accepts at most 2 decimal digits", ErrValidation)
		}
	}
	if len(intPart) < 1 || len(intPart) > maxCoordIntDigits {
		return "", fmt.Errorf("%w: coordinate integer part must be 1..6 digits", ErrValidation)
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return "", fmt.Errorf("%w: coordinate cannot have leading zeros", ErrValidation)
	}
	whole, ok := parseASCIIDigits(intPart)
	if !ok {
		return "", fmt.Errorf("%w: coordinate must contain ASCII digits only", ErrValidation)
	}
	var frac int64
	if fracPart != "" {
		parsedFrac, ok := parseASCIIDigits(fracPart)
		if !ok {
			return "", fmt.Errorf("%w: coordinate fractional part must contain ASCII digits only", ErrValidation)
		}
		if len(fracPart) == 1 {
			parsedFrac *= 10
		}
		frac = parsedFrac
	}
	minor := whole*100 + frac
	if minor > maxCoordMinorUnits {
		return "", fmt.Errorf("%w: coordinate out of NUMERIC(8,2) range", ErrValidation)
	}
	if minor == 0 {
		return "0.00", nil
	}
	sign := ""
	if neg {
		sign = "-"
	}
	return fmt.Sprintf("%s%d.%02d", sign, minor/100, minor%100), nil
}

// ParseCivilDate parses an ISO YYYY-MM-DD civil date string at UTC midnight.
func ParseCivilDate(raw string) (time.Time, error) {
	s, err := SanitizeText(raw)
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: date must use YYYY-MM-DD format", ErrValidation)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
}

func parseASCIIDigits(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// ItemValidationInput holds adaptive item attributes validated before persistence.
type ItemValidationInput struct {
	Name                string
	Category            string
	ItemKind            ItemKind
	BaseUnit            BaseUnit
	Status              RecordStatus
	MinStock            int
	ParLevel            int
	SafetyStockDays     int
	OrderingCost        *string
	HoldingCostAnnual   *string
	LastUnitCost        *string
	LastSalePrice       *string
	Currency            *string
	AssetStatus         *AssetStatus
	MaintenanceNotes    *string
	NextMaintenanceDate *time.Time
}

// ValidateItemInput enforces adaptive catalog invariants matching migrations/0002.
func ValidateItemInput(in ItemValidationInput) error {
	name, err := SanitizeText(in.Name)
	if err != nil {
		return err
	}
	if name == "" || len(name) > MaxNameBytes {
		return fmt.Errorf("%w: name must be between 1 and %d bytes", ErrValidation, MaxNameBytes)
	}
	cat, err := SanitizeText(in.Category)
	if err != nil {
		return err
	}
	if cat == "" || len(cat) > MaxCategoryBytes {
		return fmt.Errorf("%w: category must be between 1 and %d bytes", ErrValidation, MaxCategoryBytes)
	}
	if !in.ItemKind.Valid() {
		return fmt.Errorf("%w: unsupported itemKind %q", ErrValidation, in.ItemKind)
	}
	if !in.BaseUnit.Valid() {
		return fmt.Errorf("%w: unsupported baseUnit %q", ErrValidation, in.BaseUnit)
	}
	if !in.Status.Valid() {
		return fmt.Errorf("%w: unsupported status %q", ErrValidation, in.Status)
	}
	if in.MinStock < 0 {
		return fmt.Errorf("%w: minStock must be >= 0", ErrValidation)
	}
	if in.ParLevel < in.MinStock {
		return fmt.Errorf("%w: parLevel must be >= minStock", ErrValidation)
	}
	if in.SafetyStockDays < 0 {
		return fmt.Errorf("%w: safetyStockDays must be >= 0", ErrValidation)
	}

	amounts := []*string{in.OrderingCost, in.HoldingCostAnnual, in.LastUnitCost, in.LastSalePrice}
	if err := ValidateMoneyCurrencyPair(amounts, in.Currency); err != nil {
		return err
	}
	if in.HoldingCostAnnual != nil {
		_, minor, err := ParseDecimalAmount(*in.HoldingCostAnnual)
		if err != nil {
			return err
		}
		if minor <= 0 {
			return fmt.Errorf("%w: holdingCostAnnual must be > 0.00", ErrValidation)
		}
	}

	switch in.ItemKind {
	case ItemKindReusableAsset:
		if in.AssetStatus == nil || !in.AssetStatus.Valid() {
			return fmt.Errorf("%w: assetStatus is required and must be valid for reusable_asset", ErrValidation)
		}
		if in.MaintenanceNotes != nil {
			notes, err := SanitizeText(*in.MaintenanceNotes)
			if err != nil {
				return err
			}
			if len(notes) > MaxNotesBytes {
				return fmt.Errorf("%w: maintenanceNotes must be <= %d bytes", ErrValidation, MaxNotesBytes)
			}
		}
	default:
		if in.AssetStatus != nil || in.MaintenanceNotes != nil || in.NextMaintenanceDate != nil {
			return fmt.Errorf("%w: assetStatus, maintenanceNotes, and nextMaintenanceDate are only allowed for reusable_asset", ErrValidation)
		}
	}
	return nil
}

// ItemUOMInput holds attributes for a Multi-UOM conversion record.
type ItemUOMInput struct {
	UOMCode      string
	UOMLabel     string
	FactorToBase int
	Barcode      *string
	UsageRole    UOMUsageRole
}

// ValidateItemUOM checks invariants for item_uoms.
func ValidateItemUOM(in ItemUOMInput) error {
	code, err := SanitizeText(in.UOMCode)
	if err != nil {
		return err
	}
	if code == "" || len(code) > MaxUOMCodeBytes {
		return fmt.Errorf("%w: uomCode must be between 1 and %d bytes", ErrValidation, MaxUOMCodeBytes)
	}
	label, err := SanitizeText(in.UOMLabel)
	if err != nil {
		return err
	}
	if label == "" || len(label) > MaxUOMLabelBytes {
		return fmt.Errorf("%w: uomLabel must be between 1 and %d bytes", ErrValidation, MaxUOMLabelBytes)
	}
	if in.FactorToBase <= 0 {
		return fmt.Errorf("%w: factorToBase must be > 0", ErrValidation)
	}
	if in.Barcode != nil {
		bc, err := SanitizeText(*in.Barcode)
		if err != nil {
			return err
		}
		if bc == "" || len(bc) > MaxBarcodeBytes {
			return fmt.Errorf("%w: uom barcode must be between 1 and %d bytes", ErrValidation, MaxBarcodeBytes)
		}
	}
	if !in.UsageRole.Valid() {
		return fmt.Errorf("%w: unsupported usageRole %q", ErrValidation, in.UsageRole)
	}
	return nil
}

// Location represents a warehouse spatial location in magatzem.locations.
type Location struct {
	ID           uuid.UUID    `json:"id"`
	WorkspaceID  uuid.UUID    `json:"workspaceId"`
	ParentID     *uuid.UUID   `json:"parentId,omitempty"`
	Name         string       `json:"name"`
	Code         string       `json:"code"`
	LocationType LocationType `json:"locationType"`
	LocationRole LocationRole `json:"locationRole"`
	QRToken      string       `json:"qrToken"`
	RFIDEPC      *string      `json:"rfidEpc,omitempty"`
	MapX         *string      `json:"mapX,omitempty"`
	MapY         *string      `json:"mapY,omitempty"`
	Status       RecordStatus `json:"status"`
	CreatedAt    time.Time    `json:"createdAt"`
	UpdatedAt    time.Time    `json:"updatedAt"`
	Version      int          `json:"version"`
}

// LocationNode represents a Location with nested child locations for tree responses.
type LocationNode struct {
	Location
	Children []LocationNode `json:"children"`
}

// ValidateLocation validates and normalizes a Location entity in place.
func ValidateLocation(loc *Location) error {
	if loc == nil {
		return fmt.Errorf("%w: location is required", ErrValidation)
	}
	if !IsValidUUIDv7(loc.ID) {
		return fmt.Errorf("%w: id must be a valid UUIDv7", ErrValidation)
	}
	if !IsValidUUIDv7(loc.WorkspaceID) {
		return fmt.Errorf("%w: workspaceId must be a valid UUIDv7", ErrValidation)
	}
	if loc.ParentID != nil {
		if !IsValidUUIDv7(*loc.ParentID) {
			return fmt.Errorf("%w: parentId must be a valid UUIDv7", ErrValidation)
		}
		if *loc.ParentID == loc.ID {
			return &RuleError{Field: "parentId", Message: "parentId cannot reference the location itself", Unprocessable: true}
		}
	}

	name, err := SanitizeText(loc.Name)
	if err != nil {
		return err
	}
	if name == "" || len(name) > MaxNameBytes {
		return fmt.Errorf("%w: name must be between 1 and %d bytes", ErrValidation, MaxNameBytes)
	}
	loc.Name = name

	code, err := SanitizeText(loc.Code)
	if err != nil {
		return err
	}
	if code == "" || len(code) > MaxCodeBytes {
		return fmt.Errorf("%w: code must be between 1 and %d bytes", ErrValidation, MaxCodeBytes)
	}
	loc.Code = code

	if !loc.LocationType.Valid() {
		return fmt.Errorf("%w: unsupported locationType %q", ErrValidation, loc.LocationType)
	}
	if !loc.LocationRole.Valid() {
		return fmt.Errorf("%w: unsupported locationRole %q", ErrValidation, loc.LocationRole)
	}

	qrToken, err := SanitizeText(loc.QRToken)
	if err != nil {
		return err
	}
	if qrToken == "" || len(qrToken) > MaxQRTokenBytes {
		return fmt.Errorf("%w: qrToken must be between 1 and %d bytes", ErrValidation, MaxQRTokenBytes)
	}
	loc.QRToken = qrToken

	if loc.RFIDEPC != nil {
		epc, err := SanitizeText(*loc.RFIDEPC)
		if err != nil {
			return err
		}
		if epc == "" || len(epc) > MaxRFIDEPCBytes {
			return fmt.Errorf("%w: rfidEpc must be between 1 and %d bytes", ErrValidation, MaxRFIDEPCBytes)
		}
		norm := strings.ToUpper(epc)
		loc.RFIDEPC = &norm
	}

	if loc.MapX != nil {
		x, err := ParseCoordinate(*loc.MapX)
		if err != nil {
			return fmt.Errorf("%w: invalid mapX (%s)", ErrValidation, strings.TrimPrefix(err.Error(), ErrValidation.Error()+": "))
		}
		loc.MapX = &x
	}
	if loc.MapY != nil {
		y, err := ParseCoordinate(*loc.MapY)
		if err != nil {
			return fmt.Errorf("%w: invalid mapY (%s)", ErrValidation, strings.TrimPrefix(err.Error(), ErrValidation.Error()+": "))
		}
		loc.MapY = &y
	}
	if !loc.Status.Valid() {
		return fmt.Errorf("%w: unsupported status %q", ErrValidation, loc.Status)
	}
	return nil
}

// GenerateLocationQRToken generates a URL-safe random QR token for a location.
func GenerateLocationQRToken() (string, error) {
	buf := make([]byte, 18)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate location qr token: %w", err)
	}
	return "loc_" + base64.RawURLEncoding.EncodeToString(buf), nil
}

// Supplier represents a supplier record in magatzem.suppliers.
type Supplier struct {
	ID              uuid.UUID    `json:"id"`
	WorkspaceID     uuid.UUID    `json:"workspaceId"`
	Name            string       `json:"name"`
	PhoneCode       *string      `json:"phoneCode,omitempty"`
	Phone           *string      `json:"phone,omitempty"`
	Email           *string      `json:"email,omitempty"`
	AvgLeadTimeDays *int         `json:"avgLeadTimeDays,omitempty"`
	Notes           *string      `json:"notes,omitempty"`
	Status          RecordStatus `json:"status"`
	CreatedAt       time.Time    `json:"createdAt"`
	UpdatedAt       time.Time    `json:"updatedAt"`
	Version         int          `json:"version"`
}

// ValidateSupplier validates and normalizes a Supplier entity in place.
func ValidateSupplier(sup *Supplier) error {
	if sup == nil {
		return fmt.Errorf("%w: supplier is required", ErrValidation)
	}
	if !IsValidUUIDv7(sup.ID) {
		return fmt.Errorf("%w: id must be a valid UUIDv7", ErrValidation)
	}
	if !IsValidUUIDv7(sup.WorkspaceID) {
		return fmt.Errorf("%w: workspaceId must be a valid UUIDv7", ErrValidation)
	}

	name, err := SanitizeText(sup.Name)
	if err != nil {
		return err
	}
	if name == "" || len(name) > MaxNameBytes {
		return fmt.Errorf("%w: name must be between 1 and %d bytes", ErrValidation, MaxNameBytes)
	}
	sup.Name = name

	if sup.PhoneCode != nil {
		pc, err := SanitizeText(*sup.PhoneCode)
		if err != nil {
			return err
		}
		if pc == "" {
			sup.PhoneCode = nil
		} else if len(pc) > MaxPhoneCodeBytes {
			return fmt.Errorf("%w: phoneCode must be <= %d bytes", ErrValidation, MaxPhoneCodeBytes)
		} else {
			sup.PhoneCode = &pc
		}
	}

	if sup.Phone != nil {
		ph, err := SanitizeText(*sup.Phone)
		if err != nil {
			return err
		}
		if ph == "" || len(ph) > MaxPhoneBytes {
			return fmt.Errorf("%w: phone must be between 1 and %d bytes when provided", ErrValidation, MaxPhoneBytes)
		}
		sup.Phone = &ph
	}

	if sup.Email != nil {
		em, err := SanitizeText(*sup.Email)
		if err != nil {
			return err
		}
		if em == "" || len(em) > MaxEmailBytes || strings.IndexFunc(em, unicode.IsSpace) >= 0 {
			return fmt.Errorf("%w: email must be a valid non-empty address <= %d bytes", ErrValidation, MaxEmailBytes)
		}
		addr, err := mail.ParseAddress(em)
		if err != nil || addr.Address != em {
			return fmt.Errorf("%w: email must be a valid address without display name", ErrValidation)
		}
		at := strings.IndexByte(em, '@')
		if at <= 0 || at >= len(em)-1 {
			return fmt.Errorf("%w: email must include local and domain parts", ErrValidation)
		}
		sup.Email = &em
	}

	if sup.AvgLeadTimeDays != nil && *sup.AvgLeadTimeDays < 0 {
		return fmt.Errorf("%w: avgLeadTimeDays must be >= 0", ErrValidation)
	}

	if sup.Notes != nil {
		notes, err := SanitizeText(*sup.Notes)
		if err != nil {
			return err
		}
		if notes == "" {
			sup.Notes = nil
		} else if len(notes) > MaxNotesBytes {
			return fmt.Errorf("%w: notes must be <= %d bytes", ErrValidation, MaxNotesBytes)
		} else {
			sup.Notes = &notes
		}
	}

	if !sup.Status.Valid() {
		return fmt.Errorf("%w: unsupported status %q", ErrValidation, sup.Status)
	}
	return nil
}
