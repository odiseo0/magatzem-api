package contracts

import (
	analyticsdomain "github.com/odiseo0/magatzem-api/internal/analytics/domain"
	exportsdomain "github.com/odiseo0/magatzem-api/internal/exports/domain"
	importsdomain "github.com/odiseo0/magatzem-api/internal/imports/domain"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	rfiddomain "github.com/odiseo0/magatzem-api/internal/rfid/domain"
	syncdomain "github.com/odiseo0/magatzem-api/internal/sync/domain"
	wsdomain "github.com/odiseo0/magatzem-api/internal/workspaces/domain"
)

const jsonSchemaDraft202012 = "https://json-schema.org/draft/2020-12/schema"

// BuildSchemasDocument builds the JSON Schema Draft 2020-12 document exported as contracts/api-v1/schemas.json.
// Source: https://json-schema.org/draft/2020-12/json-schema-core
func BuildSchemasDocument() map[string]any {
	return map[string]any{
		"$schema":         jsonSchemaDraft202012,
		"$id":             "https://magatzem.local/contracts/api-v1/schemas.json",
		"title":           "Magatzem API v1 Public DTO & Sync Payload Schemas",
		"contractVersion": ContractVersion,
		"$defs":           BuildSchemasDefs(),
	}
}

// BuildSchemasDefs builds all shared $defs keyed by canonical DTO name.
func BuildSchemasDefs() map[string]any {
	defs := map[string]any{}

	// Primitives
	defs["UUIDv7"] = map[string]any{
		"type":        "string",
		"format":      "uuid",
		"pattern":     "^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$",
		"description": "RFC 9562 UUIDv7 lowercase canonical string.",
	}
	defs["RFC3339UTC"] = map[string]any{
		"type":        "string",
		"format":      "date-time",
		"description": "RFC 3339 timestamp in UTC.",
	}
	defs["CivilDate"] = map[string]any{
		"type":        "string",
		"format":      "date",
		"pattern":     "^[0-9]{4}-[0-9]{2}-[0-9]{2}$",
		"description": "ISO civil calendar date YYYY-MM-DD (excluding 0001-01-01).",
	}
	defs["DecimalMoney"] = map[string]any{
		"type":        "string",
		"pattern":     "^(0|[1-9][0-9]{0,9})\\.[0-9]{2}$",
		"description": "Exact non-negative NUMERIC(12,2) monetary string without float64.",
	}
	defs["DecimalAggregateMoney"] = map[string]any{
		"type":        "string",
		"pattern":     "^(0|[1-9][0-9]{0,23})\\.[0-9]{2}$",
		"description": "Exact non-negative arbitrary-precision aggregate monetary string without float64.",
	}
	defs["PositiveDecimalMoney"] = map[string]any{
		"allOf": []any{
			refDef("DecimalMoney"),
			map[string]any{"not": map[string]any{"const": "0.00"}},
		},
		"description": "Exact strictly positive (> 0.00) NUMERIC(12,2) monetary string without float64.",
	}
	defs["DecimalCoord"] = map[string]any{
		"type":        "string",
		"pattern":     "^-?(0|[1-9][0-9]{0,5})(\\.[0-9]{1,2})?$",
		"description": "Exact NUMERIC(8,2) warehouse floor coordinate string.",
	}
	defs["CurrencyISO4217"] = map[string]any{
		"type":    "string",
		"pattern": "^[A-Z]{3}$",
	}

	// Enums
	defs["PermissionLevel"] = strEnum(wsdomain.PermissionNone, wsdomain.PermissionGranted)
	defs["WorkspaceRole"] = strEnum("owner", "member", "integration")
	defs["IntegrationScope"] = strEnum(
		wsdomain.ScopeRFIDIngest,
		wsdomain.ScopeInventoryRead,
		wsdomain.ScopeInventoryUse,
		wsdomain.ScopeInventoryManage,
	)
	defs["RecordStatus"] = strEnum(string(invdomain.StatusActive), string(invdomain.StatusInactive))
	defs["ItemKind"] = strEnum(
		string(invdomain.ItemKindConsumable),
		string(invdomain.ItemKindExpirableConsumable),
		string(invdomain.ItemKindReusableAsset),
	)
	defs["BaseUnit"] = strEnum(
		string(invdomain.BaseUnitUnit),
		string(invdomain.BaseUnitBox),
		string(invdomain.BaseUnitPack),
		string(invdomain.BaseUnitBottle),
		string(invdomain.BaseUnitRoll),
		string(invdomain.BaseUnitSet),
		string(invdomain.BaseUnitKit),
		string(invdomain.BaseUnitTray),
	)
	defs["AssetStatus"] = strEnum(
		string(invdomain.AssetStatusOperational),
		string(invdomain.AssetStatusMaintenance),
		string(invdomain.AssetStatusDamaged),
		string(invdomain.AssetStatusRetired),
		string(invdomain.AssetStatusInSterilization),
	)
	defs["UOMUsageRole"] = strEnum(
		string(invdomain.UOMUsageRolePurchase),
		string(invdomain.UOMUsageRoleStorage),
		string(invdomain.UOMUsageRoleDispatch),
	)
	defs["LocationType"] = strEnum(
		string(invdomain.LocationTypeWarehouse),
		string(invdomain.LocationTypeZone),
		string(invdomain.LocationTypeAisle),
		string(invdomain.LocationTypeRack),
		string(invdomain.LocationTypeBin),
	)
	defs["LocationRole"] = strEnum(
		string(invdomain.LocationRolePickFace),
		string(invdomain.LocationRoleReserve),
		string(invdomain.LocationRoleDock),
		string(invdomain.LocationRoleQuarantine),
		string(invdomain.LocationRoleTransit),
	)
	defs["ItemAlertStatus"] = strEnum(
		string(invdomain.ItemAlertOutOfStock),
		string(invdomain.ItemAlertLowStock),
		string(invdomain.ItemAlertOK),
	)
	defs["MovementKind"] = strEnum(
		string(invdomain.MovementPurchaseIn),
		string(invdomain.MovementUsageOut),
		string(invdomain.MovementSaleOut),
		string(invdomain.MovementTransferOut),
		string(invdomain.MovementTransferIn),
		string(invdomain.MovementCycleCountAdjustment),
		string(invdomain.MovementWasteExpired),
		string(invdomain.MovementWasteDamaged),
		string(invdomain.MovementShrinkage),
		string(invdomain.MovementReturnIn),
		string(invdomain.MovementAssetStatusChange),
	)
	defs["RecordMovementKind"] = strEnum(
		string(invdomain.MovementPurchaseIn),
		string(invdomain.MovementUsageOut),
		string(invdomain.MovementSaleOut),
		string(invdomain.MovementTransferOut),
		string(invdomain.MovementCycleCountAdjustment),
		string(invdomain.MovementWasteExpired),
		string(invdomain.MovementWasteDamaged),
		string(invdomain.MovementShrinkage),
		string(invdomain.MovementReturnIn),
		string(invdomain.MovementAssetStatusChange),
	)
	defs["ItemLookupMatchBy"] = strEnum(
		string(invdomain.ItemLookupMatchItemBarcode),
		string(invdomain.ItemLookupMatchUOMBarcode),
		string(invdomain.ItemLookupMatchItemQRToken),
	)
	defs["RFIDTagType"] = strEnum(
		string(invdomain.RFIDTagTypeUHF),
		string(invdomain.RFIDTagTypeNFC),
	)
	defs["RFIDTargetType"] = strEnum(
		string(invdomain.RFIDTargetItemUnit),
		string(invdomain.RFIDTargetItemUOMPack),
		string(invdomain.RFIDTargetBatch),
		string(invdomain.RFIDTargetReusableAsset),
		string(invdomain.RFIDTargetLocation),
	)
	defs["RFIDTagStatus"] = strEnum(
		string(invdomain.RFIDTagStatusActive),
		string(invdomain.RFIDTagStatusDispatched),
		string(invdomain.RFIDTagStatusDetached),
		string(invdomain.RFIDTagStatusDamaged),
		string(invdomain.RFIDTagStatusLost),
	)
	defs["CaptureMethod"] = strEnum(
		string(invdomain.CaptureMethodManual),
		string(invdomain.CaptureMethodBarcode),
		string(invdomain.CaptureMethodQR),
		string(invdomain.CaptureMethodRFIDUHF),
		string(invdomain.CaptureMethodRFIDNFC),
		string(invdomain.CaptureMethodExternalAPI),
	)
	defs["ScanCaptureMethod"] = strEnum(
		string(invdomain.CaptureMethodBarcode),
		string(invdomain.CaptureMethodQR),
		string(invdomain.CaptureMethodRFIDUHF),
		string(invdomain.CaptureMethodRFIDNFC),
	)
	defs["BatchStatus"] = strEnum(
		string(invdomain.BatchStatusActive),
		string(invdomain.BatchStatusQuarantined),
		string(invdomain.BatchStatusDepleted),
	)
	defs["ExpiryBand"] = strEnum(
		string(invdomain.ExpiryBandExpired),
		string(invdomain.ExpiryBandExpiring30d),
		string(invdomain.ExpiryBandExpiring60d),
		string(invdomain.ExpiryBandExpiring90d),
		string(invdomain.ExpiryBandValid),
	)
	defs["SyncAudience"] = strEnum(syncdomain.AudienceInventory, syncdomain.AudienceMembers)
	defs["SyncChangeKind"] = strEnum("upsert", "delete")
	defs["SyncReceiptStatus"] = strEnum(
		string(syncdomain.ReceiptApplied),
		string(syncdomain.ReceiptConflict),
		string(syncdomain.ReceiptRejected),
	)
	defs["ErrorCode"] = strEnum(
		httputil.CodeValidationError,
		httputil.CodeUnauthorized,
		httputil.CodeForbiddenPermission,
		httputil.CodeNotFound,
		httputil.CodeVersionConflict,
		httputil.CodeInsufficientStock,
		httputil.CodeExpiredBatchBlocked,
		httputil.CodeQuarantinedBatchBlocked,
		httputil.CodeBatchRequiredPositiveAdjust,
		httputil.CodeDuplicateEPC,
		httputil.CodeUnknownRFIDTag,
		httputil.CodeMediaNotConfirmed,
		httputil.CodeInternalError,
	)

	// Error & Health
	defs["ErrorBody"] = objSchema(map[string]any{
		"code":      refDef("ErrorCode"),
		"message":   strProp(1, 0),
		"details":   map[string]any{"type": "object", "additionalProperties": true},
		"requestId": map[string]any{"type": "string"},
	}, "code", "message", "requestId")
	defs["ErrorEnvelope"] = objSchema(map[string]any{
		"error": refDef("ErrorBody"),
	}, "error")
	defs["HealthResponse"] = objSchema(map[string]any{
		"status": strEnum("ok"),
	}, "status")

	// Auth & Workspaces
	defs["AuthPublicConfig"] = objSchema(map[string]any{
		"provider":  strEnum("authentik"),
		"issuerUrl": map[string]any{"type": "string", "format": "uri"},
		"audience":  strProp(1, 0),
		"clientId":  strProp(1, 0),
	}, "provider", "issuerUrl", "audience", "clientId")
	defs["WorkspaceSummary"] = objSchema(map[string]any{
		"workspaceId":     refDef("UUIDv7"),
		"name":            strProp(1, 200),
		"timeZone":        strProp(1, 100),
		"defaultCurrency": refDef("CurrencyISO4217"),
		"status":          strEnum("active", "archived"),
		"role":            strEnum("owner", "member"),
		"inventoryRead":   refDef("PermissionLevel"),
		"inventoryUse":    refDef("PermissionLevel"),
		"inventoryManage": refDef("PermissionLevel"),
		"analyticsRead":   refDef("PermissionLevel"),
	}, "workspaceId", "name", "timeZone", "defaultCurrency", "status", "role", "inventoryRead", "inventoryUse", "inventoryManage", "analyticsRead")
	defs["UserProfile"] = objSchema(map[string]any{
		"userId":     refDef("UUIDv7"),
		"email":      strProp(1, 320),
		"fullName":   strProp(1, 200),
		"status":     strEnum("active", "disabled"),
		"workspaces": arrOf(refDef("WorkspaceSummary")),
	}, "userId", "email", "fullName", "status", "workspaces")

	defs["Permissions"] = objSchema(map[string]any{
		"inventoryRead":   refDef("PermissionLevel"),
		"inventoryUse":    refDef("PermissionLevel"),
		"inventoryManage": refDef("PermissionLevel"),
		"analyticsRead":   refDef("PermissionLevel"),
	}, "inventoryRead", "inventoryUse", "inventoryManage", "analyticsRead")
	defs["WorkspaceContext"] = objSchema(map[string]any{
		"workspaceId":     refDef("UUIDv7"),
		"name":            strProp(1, 200),
		"timeZone":        strProp(1, 100),
		"defaultCurrency": refDef("CurrencyISO4217"),
		"status":          strEnum("active", "archived"),
		"role":            refDef("WorkspaceRole"),
		"permissions":     refDef("Permissions"),
	}, "workspaceId", "name", "timeZone", "defaultCurrency", "status", "role", "permissions")
	defs["Member"] = objSchema(map[string]any{
		"id":          refDef("UUIDv7"),
		"workspaceId": refDef("UUIDv7"),
		"userId":      refDef("UUIDv7"),
		"email":       strProp(1, 320),
		"fullName":    strProp(1, 200),
		"userStatus":  strEnum("active", "disabled"),
		"role":        strEnum("owner", "member"),
		"permissions": refDef("Permissions"),
		"status":      strEnum("active", "revoked"),
		"version":     intProp(1, invdomain.MaxInt32Qty),
		"createdAt":   refDef("RFC3339UTC"),
		"updatedAt":   refDef("RFC3339UTC"),
	}, "id", "workspaceId", "userId", "email", "fullName", "userStatus", "role", "permissions", "status", "version", "createdAt", "updatedAt")
	defs["MemberListResponse"] = objSchema(map[string]any{
		"items": arrOf(refDef("Member")),
	}, "items")
	defs["UpdateMemberPermissionsRequest"] = objSchema(map[string]any{
		"inventoryRead":   refDef("PermissionLevel"),
		"inventoryUse":    refDef("PermissionLevel"),
		"inventoryManage": refDef("PermissionLevel"),
		"analyticsRead":   refDef("PermissionLevel"),
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
	}, "inventoryRead", "inventoryUse", "inventoryManage", "analyticsRead")
	defs["IntegrationTokenView"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"name":            strProp(1, wsdomain.MaxTokenNameBytes),
		"tokenPrefix":     strProp(1, 32),
		"scopes":          arrOf(refDef("IntegrationScope")),
		"status":          strEnum("active", "revoked"),
		"expiresAt":       refDef("RFC3339UTC"),
		"lastUsedAt":      refDef("RFC3339UTC"),
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
	}, "id", "workspaceId", "name", "tokenPrefix", "scopes", "status", "createdByUserId", "createdAt", "updatedAt")
	defs["IntegrationTokenListResponse"] = objSchema(map[string]any{
		"items": arrOf(refDef("IntegrationTokenView")),
	}, "items")
	defs["CreatedIntegrationToken"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"name":            strProp(1, wsdomain.MaxTokenNameBytes),
		"tokenPrefix":     strProp(1, 32),
		"scopes":          arrOf(refDef("IntegrationScope")),
		"status":          strEnum("active", "revoked"),
		"expiresAt":       refDef("RFC3339UTC"),
		"lastUsedAt":      refDef("RFC3339UTC"),
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"token":           strProp(16, 256),
	}, "id", "workspaceId", "name", "tokenPrefix", "scopes", "status", "createdByUserId", "createdAt", "updatedAt", "token")
	defs["CreateIntegrationTokenRequest"] = objSchema(map[string]any{
		"name": strProp(1, wsdomain.MaxTokenNameBytes),
		"scopes": map[string]any{
			"type":     "array",
			"items":    refDef("IntegrationScope"),
			"minItems": 1,
			"maxItems": wsdomain.MaxTokenScopes,
		},
		"expiresAt": nullable(refDef("RFC3339UTC")),
	}, "name", "scopes")

	// Locations
	locProps := locationProps()
	defs["Location"] = objSchema(locProps, "id", "workspaceId", "name", "code", "locationType", "locationRole", "qrToken", "status", "createdAt", "updatedAt", "version")
	locNodeProps := copyProps(locProps)
	locNodeProps["children"] = arrOf(refDef("LocationNode"))
	defs["LocationNode"] = objSchema(locNodeProps, "id", "workspaceId", "name", "code", "locationType", "locationRole", "qrToken", "status", "createdAt", "updatedAt", "version", "children")
	defs["LocationListResponse"] = pagedListSchema("Location")
	defs["LocationTreeResponse"] = objSchema(map[string]any{
		"items": arrOf(refDef("LocationNode")),
		"total": intProp(0, invdomain.MaxInt32Qty),
	}, "items", "total")

	createLocProps := map[string]any{
		"id":           nullable(refDef("UUIDv7")),
		"parentId":     nullable(refDef("UUIDv7")),
		"name":         strProp(1, invdomain.MaxNameBytes),
		"code":         strProp(1, invdomain.MaxCodeBytes),
		"locationType": refDef("LocationType"),
		"locationRole": nullable(refDef("LocationRole")),
		"qrToken":      nullable(strProp(1, invdomain.MaxQRTokenBytes)),
		"rfidEpc":      nullable(strProp(1, invdomain.MaxRFIDEPCBytes)),
		"mapX":         nullable(refDef("DecimalCoord")),
		"mapY":         nullable(refDef("DecimalCoord")),
		"status":       nullable(refDef("RecordStatus")),
	}
	defs["CreateLocationRequest"] = objSchema(createLocProps, "name", "code", "locationType")
	defs["SyncCreateLocationPayload"] = objSchema(createLocProps, "name", "code", "locationType")

	updateLocProps := map[string]any{
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
		"parentId":        nullable(refDef("UUIDv7")),
		"name":            strProp(1, invdomain.MaxNameBytes),
		"code":            strProp(1, invdomain.MaxCodeBytes),
		"locationType":    refDef("LocationType"),
		"locationRole":    refDef("LocationRole"),
		"qrToken":         strProp(1, invdomain.MaxQRTokenBytes),
		"rfidEpc":         nullable(strProp(1, invdomain.MaxRFIDEPCBytes)),
		"mapX":            nullable(refDef("DecimalCoord")),
		"mapY":            nullable(refDef("DecimalCoord")),
		"status":          refDef("RecordStatus"),
	}
	defs["UpdateLocationRequest"] = objSchemaMinProps(copyProps(updateLocProps), 2, "expectedVersion")
	syncUpdateLocProps := copyProps(updateLocProps)
	syncUpdateLocProps["locationId"] = refDef("UUIDv7")
	defs["SyncUpdateLocationPayload"] = objSchemaMinProps(syncUpdateLocProps, 3, "locationId", "expectedVersion")

	// Suppliers
	defs["Supplier"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"name":            strProp(1, invdomain.MaxNameBytes),
		"phoneCode":       strProp(1, invdomain.MaxPhoneCodeBytes),
		"phone":           strProp(1, invdomain.MaxPhoneBytes),
		"email":           strProp(1, invdomain.MaxEmailBytes),
		"avgLeadTimeDays": intProp(0, invdomain.MaxInt32Qty),
		"notes":           strProp(1, invdomain.MaxNotesBytes),
		"status":          refDef("RecordStatus"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "name", "status", "createdAt", "updatedAt", "version")
	defs["SupplierListResponse"] = pagedListSchema("Supplier")

	createSupProps := map[string]any{
		"id":              nullable(refDef("UUIDv7")),
		"name":            strProp(1, invdomain.MaxNameBytes),
		"phoneCode":       nullable(strProp(0, invdomain.MaxPhoneCodeBytes)),
		"phone":           nullable(strProp(1, invdomain.MaxPhoneBytes)),
		"email":           nullable(strProp(1, invdomain.MaxEmailBytes)),
		"avgLeadTimeDays": nullable(intProp(0, invdomain.MaxInt32Qty)),
		"notes":           nullable(strProp(0, invdomain.MaxNotesBytes)),
		"status":          nullable(refDef("RecordStatus")),
	}
	defs["CreateSupplierRequest"] = objSchema(createSupProps, "name")
	defs["SyncCreateSupplierPayload"] = objSchema(createSupProps, "name")

	updateSupProps := map[string]any{
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
		"name":            strProp(1, invdomain.MaxNameBytes),
		"phoneCode":       nullable(strProp(0, invdomain.MaxPhoneCodeBytes)),
		"phone":           nullable(strProp(1, invdomain.MaxPhoneBytes)),
		"email":           nullable(strProp(1, invdomain.MaxEmailBytes)),
		"avgLeadTimeDays": nullable(intProp(0, invdomain.MaxInt32Qty)),
		"notes":           nullable(strProp(0, invdomain.MaxNotesBytes)),
		"status":          refDef("RecordStatus"),
	}
	defs["UpdateSupplierRequest"] = objSchemaMinProps(copyProps(updateSupProps), 2, "expectedVersion")
	syncUpdateSupProps := copyProps(updateSupProps)
	syncUpdateSupProps["supplierId"] = refDef("UUIDv7")
	defs["SyncUpdateSupplierPayload"] = objSchemaMinProps(syncUpdateSupProps, 3, "supplierId", "expectedVersion")

	// Items & UOMs
	defs["ItemUOM"] = objSchema(map[string]any{
		"id":           refDef("UUIDv7"),
		"workspaceId":  refDef("UUIDv7"),
		"itemId":       refDef("UUIDv7"),
		"uomCode":      strProp(1, invdomain.MaxUOMCodeBytes),
		"uomLabel":     strProp(1, invdomain.MaxUOMLabelBytes),
		"factorToBase": intProp(1, invdomain.MaxInt32Qty),
		"barcode":      strProp(1, invdomain.MaxBarcodeBytes),
		"usageRole":    refDef("UOMUsageRole"),
		"createdAt":    refDef("RFC3339UTC"),
		"updatedAt":    refDef("RFC3339UTC"),
		"version":      intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "itemId", "uomCode", "uomLabel", "factorToBase", "usageRole", "createdAt", "updatedAt", "version")
	defs["ItemUOMWriteInput"] = objSchema(map[string]any{
		"id":           nullable(refDef("UUIDv7")),
		"uomCode":      strProp(1, invdomain.MaxUOMCodeBytes),
		"uomLabel":     strProp(1, invdomain.MaxUOMLabelBytes),
		"factorToBase": intProp(1, invdomain.MaxInt32Qty),
		"barcode":      nullable(strProp(1, invdomain.MaxBarcodeBytes)),
		"usageRole":    refDef("UOMUsageRole"),
	}, "uomCode", "uomLabel", "factorToBase", "usageRole")
	defs["SyncUpsertItemUomPayload"] = objSchema(map[string]any{
		"itemId":          refDef("UUIDv7"),
		"id":              nullable(refDef("UUIDv7")),
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
		"uomCode":         strProp(1, invdomain.MaxUOMCodeBytes),
		"uomLabel":        strProp(1, invdomain.MaxUOMLabelBytes),
		"factorToBase":    intProp(1, invdomain.MaxInt32Qty),
		"barcode":         nullable(strProp(1, invdomain.MaxBarcodeBytes)),
		"usageRole":       refDef("UOMUsageRole"),
	}, "itemId", "uomCode", "uomLabel", "factorToBase", "usageRole")

	itemProps := itemResponseProps()
	defs["Item"] = objSchema(itemProps, "id", "workspaceId", "qrToken", "name", "itemKind", "category", "customAttributes", "baseUnit", "minStock", "parLevel", "safetyStockDays", "status", "createdAt", "updatedAt", "version")

	itemSummaryProps := copyProps(itemProps)
	itemSummaryProps["totalQtyOnHand"] = intProp(0, invdomain.MaxInt32Qty)
	itemSummaryProps["alertStatus"] = refDef("ItemAlertStatus")
	defs["ItemSummary"] = objSchema(itemSummaryProps, "id", "workspaceId", "qrToken", "name", "itemKind", "category", "customAttributes", "baseUnit", "minStock", "parLevel", "safetyStockDays", "status", "createdAt", "updatedAt", "version", "totalQtyOnHand", "alertStatus")
	defs["ItemListResponse"] = pagedListSchema("ItemSummary")

	itemWithUOMsProps := copyProps(itemProps)
	itemWithUOMsProps["uoms"] = arrOf(refDef("ItemUOM"))
	defs["ItemWithUOMs"] = objSchema(itemWithUOMsProps, "id", "workspaceId", "qrToken", "name", "itemKind", "category", "customAttributes", "baseUnit", "minStock", "parLevel", "safetyStockDays", "status", "createdAt", "updatedAt", "version", "uoms")

	defs["StockBalance"] = objSchema(map[string]any{
		"workspaceId": refDef("UUIDv7"),
		"itemId":      refDef("UUIDv7"),
		"locationId":  refDef("UUIDv7"),
		"qtyOnHand":   intProp(0, invdomain.MaxInt32Qty),
		"updatedAt":   refDef("RFC3339UTC"),
	}, "workspaceId", "itemId", "locationId", "qtyOnHand", "updatedAt")

	defs["Batch"] = objSchema(map[string]any{
		"id":               refDef("UUIDv7"),
		"workspaceId":      refDef("UUIDv7"),
		"itemId":           refDef("UUIDv7"),
		"locationId":       refDef("UUIDv7"),
		"batchCode":        strProp(1, invdomain.MaxCodeBytes),
		"expiresAt":        refDef("CivilDate"),
		"qtyRemaining":     intProp(0, invdomain.MaxInt32Qty),
		"status":           refDef("BatchStatus"),
		"quarantineReason": strProp(1, invdomain.MaxReasonBytes),
		"expiryBand":       refDef("ExpiryBand"),
		"createdAt":        refDef("RFC3339UTC"),
		"updatedAt":        refDef("RFC3339UTC"),
		"version":          intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "itemId", "locationId", "batchCode", "expiresAt", "qtyRemaining", "status", "createdAt", "updatedAt", "version")

	defs["RFIDTagSummary"] = objSchema(map[string]any{
		"id":         refDef("UUIDv7"),
		"epc":        strProp(1, 128),
		"tid":        strProp(1, 128),
		"tagType":    refDef("RFIDTagType"),
		"targetType": refDef("RFIDTargetType"),
		"itemUomId":  refDef("UUIDv7"),
		"batchId":    refDef("UUIDv7"),
		"locationId": refDef("UUIDv7"),
		"status":     refDef("RFIDTagStatus"),
		"assignedAt": refDef("RFC3339UTC"),
		"lastSeenAt": refDef("RFC3339UTC"),
	}, "id", "epc", "tagType", "targetType", "status", "assignedAt")

	itemDetailProps := copyProps(itemSummaryProps)
	itemDetailProps["uoms"] = arrOf(refDef("ItemUOM"))
	itemDetailProps["stockBalances"] = arrOf(refDef("StockBalance"))
	itemDetailProps["batches"] = arrOf(refDef("Batch"))
	itemDetailProps["rfidTags"] = arrOf(refDef("RFIDTagSummary"))
	defs["ItemDetail"] = objSchema(itemDetailProps, "id", "workspaceId", "qrToken", "name", "itemKind", "category", "customAttributes", "baseUnit", "minStock", "parLevel", "safetyStockDays", "status", "createdAt", "updatedAt", "version", "totalQtyOnHand", "alertStatus", "uoms", "stockBalances", "batches", "rfidTags")

	defs["ItemLookupResult"] = objSchema(map[string]any{
		"item":         refDef("Item"),
		"matchedBy":    refDef("ItemLookupMatchBy"),
		"matchedUom":   refDef("ItemUOM"),
		"factorToBase": intProp(1, invdomain.MaxInt32Qty),
	}, "item", "matchedBy", "factorToBase")

	createItemProps := map[string]any{
		"id":                  nullable(refDef("UUIDv7")),
		"sku":                 nullable(strProp(1, invdomain.MaxSKUBytes)),
		"barcode":             nullable(strProp(1, invdomain.MaxBarcodeBytes)),
		"qrToken":             nullable(strProp(1, invdomain.MaxQRTokenBytes)),
		"name":                strProp(1, invdomain.MaxNameBytes),
		"photoMediaId":        nullable(refDef("UUIDv7")),
		"templateItemCode":    nullable(strProp(1, invdomain.MaxTemplateItemCodeBytes)),
		"itemKind":            refDef("ItemKind"),
		"category":            strProp(1, invdomain.MaxCategoryBytes),
		"customAttributes":    nullable(map[string]any{"type": "object", "additionalProperties": true}),
		"baseUnit":            refDef("BaseUnit"),
		"packSizeNote":        nullable(strProp(0, invdomain.MaxPackSizeNoteBytes)),
		"minStock":            intProp(0, invdomain.MaxInt32Qty),
		"parLevel":            intProp(0, invdomain.MaxInt32Qty),
		"safetyStockDays":     intProp(0, invdomain.MaxInt32Qty),
		"orderingCost":        nullable(refDef("DecimalMoney")),
		"holdingCostAnnual":   nullable(refDef("PositiveDecimalMoney")),
		"preferredSupplierId": nullable(refDef("UUIDv7")),
		"defaultLocationId":   nullable(refDef("UUIDv7")),
		"assetStatus":         nullable(refDef("AssetStatus")),
		"maintenanceNotes":    nullable(strProp(0, invdomain.MaxNotesBytes)),
		"nextMaintenanceDate": nullable(refDef("CivilDate")),
		"lastUnitCost":        nullable(refDef("DecimalMoney")),
		"lastSalePrice":       nullable(refDef("DecimalMoney")),
		"currency":            nullable(refDef("CurrencyISO4217")),
		"notes":               nullable(strProp(0, invdomain.MaxNotesBytes)),
		"status":              nullable(refDef("RecordStatus")),
		"uoms": map[string]any{
			"type":     "array",
			"items":    refDef("ItemUOMWriteInput"),
			"maxItems": invdomain.MaxItemUOMsPerItem,
		},
	}
	defs["CreateItemRequest"] = objSchema(createItemProps, "name", "itemKind", "category", "baseUnit")
	defs["SyncCreateItemPayload"] = objSchema(createItemProps, "name", "itemKind", "category", "baseUnit")

	updateItemProps := map[string]any{
		"expectedVersion":     intProp(1, invdomain.MaxInt32Qty),
		"sku":                 nullable(strProp(1, invdomain.MaxSKUBytes)),
		"barcode":             nullable(strProp(1, invdomain.MaxBarcodeBytes)),
		"qrToken":             strProp(1, invdomain.MaxQRTokenBytes),
		"name":                strProp(1, invdomain.MaxNameBytes),
		"photoMediaId":        nullable(refDef("UUIDv7")),
		"templateItemCode":    nullable(strProp(1, invdomain.MaxTemplateItemCodeBytes)),
		"itemKind":            refDef("ItemKind"),
		"category":            strProp(1, invdomain.MaxCategoryBytes),
		"customAttributes":    map[string]any{"type": "object", "additionalProperties": true},
		"baseUnit":            refDef("BaseUnit"),
		"packSizeNote":        nullable(strProp(0, invdomain.MaxPackSizeNoteBytes)),
		"minStock":            intProp(0, invdomain.MaxInt32Qty),
		"parLevel":            intProp(0, invdomain.MaxInt32Qty),
		"safetyStockDays":     intProp(0, invdomain.MaxInt32Qty),
		"orderingCost":        nullable(refDef("DecimalMoney")),
		"holdingCostAnnual":   nullable(refDef("PositiveDecimalMoney")),
		"preferredSupplierId": nullable(refDef("UUIDv7")),
		"defaultLocationId":   nullable(refDef("UUIDv7")),
		"assetStatus":         nullable(refDef("AssetStatus")),
		"maintenanceNotes":    nullable(strProp(0, invdomain.MaxNotesBytes)),
		"nextMaintenanceDate": nullable(refDef("CivilDate")),
		"lastUnitCost":        nullable(refDef("DecimalMoney")),
		"lastSalePrice":       nullable(refDef("DecimalMoney")),
		"currency":            nullable(refDef("CurrencyISO4217")),
		"notes":               nullable(strProp(0, invdomain.MaxNotesBytes)),
		"status":              refDef("RecordStatus"),
		"uoms": map[string]any{
			"type":     "array",
			"items":    refDef("ItemUOMWriteInput"),
			"maxItems": invdomain.MaxItemUOMsPerItem,
		},
	}
	defs["UpdateItemRequest"] = objSchemaMinProps(copyProps(updateItemProps), 2, "expectedVersion")
	syncUpdateItemProps := copyProps(updateItemProps)
	syncUpdateItemProps["itemId"] = refDef("UUIDv7")
	defs["SyncUpdateItemPayload"] = objSchemaMinProps(syncUpdateItemProps, 3, "itemId", "expectedVersion")

	// Movements & Batches
	defs["Movement"] = objSchema(map[string]any{
		"id":                 refDef("UUIDv7"),
		"workspaceId":        refDef("UUIDv7"),
		"itemId":             refDef("UUIDv7"),
		"locationId":         refDef("UUIDv7"),
		"targetLocationId":   refDef("UUIDv7"),
		"batchId":            refDef("UUIDv7"),
		"rfidTagId":          refDef("UUIDv7"),
		"restockOrderId":     refDef("UUIDv7"),
		"cycleCountId":       refDef("UUIDv7"),
		"scanSessionId":      refDef("UUIDv7"),
		"movementKind":       refDef("MovementKind"),
		"captureMethod":      refDef("CaptureMethod"),
		"qtyDelta":           intProp(-invdomain.MaxInt32Qty, invdomain.MaxInt32Qty),
		"qtyBefore":          intProp(0, invdomain.MaxInt32Qty),
		"qtyAfter":           intProp(0, invdomain.MaxInt32Qty),
		"unitCost":           refDef("DecimalMoney"),
		"unitSalePrice":      refDef("DecimalMoney"),
		"currency":           refDef("CurrencyISO4217"),
		"reason":             strProp(1, invdomain.MaxReasonBytes),
		"actorUserId":        refDef("UUIDv7"),
		"integrationTokenId": refDef("UUIDv7"),
		"operationId":        refDef("UUIDv7"),
		"occurredAt":         refDef("RFC3339UTC"),
		"createdAt":          refDef("RFC3339UTC"),
	}, "id", "workspaceId", "itemId", "locationId", "movementKind", "captureMethod", "qtyDelta", "qtyBefore", "qtyAfter", "occurredAt", "createdAt")
	defs["MovementListResponse"] = pagedListSchema("Movement")
	defs["BatchListResponse"] = pagedListSchema("Batch")

	recMovProps := map[string]any{
		"itemId":           refDef("UUIDv7"),
		"locationId":       refDef("UUIDv7"),
		"targetLocationId": nullable(refDef("UUIDv7")),
		"movementKind":     refDef("RecordMovementKind"),
		"captureMethod":    nullable(refDef("CaptureMethod")),
		"qtyDelta":         intProp(-invdomain.MaxInt32Qty, invdomain.MaxInt32Qty),
		"batchId":          nullable(refDef("UUIDv7")),
		"batchCode":        nullable(strProp(1, invdomain.MaxCodeBytes)),
		"expiresAt":        nullable(refDef("CivilDate")),
		"newAssetStatus":   nullable(refDef("AssetStatus")),
		"unitCost":         nullable(refDef("DecimalMoney")),
		"unitSalePrice":    nullable(refDef("DecimalMoney")),
		"currency":         nullable(refDef("CurrencyISO4217")),
		"reason":           nullable(strProp(1, invdomain.MaxReasonBytes)),
		"rfidTagId":        nullable(refDef("UUIDv7")),
		"operationId":      nullable(refDef("UUIDv7")),
		"occurredAt":       nullable(refDef("RFC3339UTC")),
	}
	defs["RecordMovementRequest"] = objSchema(recMovProps, "itemId", "locationId", "movementKind", "qtyDelta")
	defs["SyncRecordMovementPayload"] = objSchema(recMovProps, "itemId", "locationId", "movementKind", "qtyDelta")
	defs["RecordMovementResult"] = objSchema(map[string]any{
		"movements":     arrOf(refDef("Movement")),
		"stockBalances": arrOf(refDef("StockBalance")),
		"batches":       arrOf(refDef("Batch")),
		"item":          refDef("Item"),
	}, "movements", "stockBalances")

	quarProps := map[string]any{
		"expectedVersion":  intProp(1, invdomain.MaxInt32Qty),
		"quarantineReason": strProp(1, invdomain.MaxReasonBytes),
	}
	defs["QuarantineBatchRequest"] = objSchema(copyProps(quarProps), "expectedVersion", "quarantineReason")
	syncQuarProps := copyProps(quarProps)
	syncQuarProps["batchId"] = refDef("UUIDv7")
	defs["SyncQuarantineBatchPayload"] = objSchema(syncQuarProps, "batchId", "expectedVersion", "quarantineReason")

	relProps := map[string]any{
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
	}
	defs["ReleaseBatchRequest"] = objSchema(copyProps(relProps), "expectedVersion")
	syncRelProps := copyProps(relProps)
	syncRelProps["batchId"] = refDef("UUIDv7")
	defs["SyncReleaseBatchPayload"] = objSchema(syncRelProps, "batchId", "expectedVersion")

	// Sync DTOs
	defs["SyncSnapshot"] = objSchema(map[string]any{
		"cursor":            int64Prop(0),
		"generatedAt":       refDef("RFC3339UTC"),
		"workspace":         refDef("WorkspaceContext"),
		"locations":         arrOf(refDef("Location")),
		"suppliers":         arrOf(refDef("Supplier")),
		"items":             arrOf(refDef("Item")),
		"itemUoms":          arrOf(refDef("ItemUOM")),
		"stockBalances":     arrOf(refDef("StockBalance")),
		"batches":           arrOf(refDef("Batch")),
		"rfidTags":          arrOf(refDef("RFIDTag")),
		"movements":         arrOf(refDef("Movement")),
		"restockOrders":     arrOf(refDef("RestockOrder")),
		"restockOrderItems": arrOf(refDef("RestockOrderItem")),
		"cycleCounts":       arrOf(refDef("CycleCount")),
		"incidents":         arrOf(refDef("Incident")),
	}, "cursor", "generatedAt", "workspace", "locations", "suppliers", "items", "itemUoms", "stockBalances", "batches", "rfidTags", "movements", "restockOrders", "restockOrderItems", "cycleCounts", "incidents")

	defs["SyncChange"] = objSchema(map[string]any{
		"seq":        int64Prop(1),
		"audience":   refDef("SyncAudience"),
		"entityType": strProp(1, 64),
		"entityId":   refDef("UUIDv7"),
		"changeKind": refDef("SyncChangeKind"),
		"payload":    map[string]any{"type": "object", "additionalProperties": true},
		"occurredAt": refDef("RFC3339UTC"),
	}, "seq", "audience", "entityType", "entityId", "changeKind", "payload", "occurredAt")
	defs["SyncChangesResult"] = objSchema(map[string]any{
		"cursor":           int64Prop(0),
		"nextCursor":       int64Prop(0),
		"hasMore":          map[string]any{"type": "boolean"},
		"requiresSnapshot": map[string]any{"type": "boolean"},
		"changes":          arrOf(refDef("SyncChange")),
	}, "cursor", "nextCursor", "hasMore", "requiresSnapshot", "changes")

	defs["SyncOperationEnvelope"] = objSchema(map[string]any{
		"operationId": refDef("UUIDv7"),
		"action":      strProp(1, 80),
		"occurredAt":  nullable(refDef("RFC3339UTC")),
		"payload":     map[string]any{"type": "object", "additionalProperties": true},
	}, "operationId", "action", "payload")
	defs["SyncOperationsRequest"] = objSchema(map[string]any{
		"deviceId": strProp(1, syncdomain.MaxDeviceIDBytes),
		"operations": map[string]any{
			"type":     "array",
			"items":    refDef("SyncOperationEnvelope"),
			"minItems": 1,
			"maxItems": syncdomain.MaxBatchOperations,
		},
	}, "deviceId", "operations")
	defs["SyncOperationReceipt"] = objSchema(map[string]any{
		"operationId": refDef("UUIDv7"),
		"status":      refDef("SyncReceiptStatus"),
		"cursor":      int64Prop(1),
		"errorCode":   refDef("ErrorCode"),
		"message":     map[string]any{"type": "string"},
		"details":     map[string]any{"type": "object", "additionalProperties": true},
	}, "operationId", "status")
	defs["SyncOperationsResult"] = objSchema(map[string]any{
		"results": arrOf(refDef("SyncOperationReceipt")),
	}, "results")

	// Phase 2 & 3 Media Enums
	defs["ClientUploadMediaPurpose"] = strEnum(
		string(mediadomain.PurposeItemPhoto),
		string(mediadomain.PurposeIncidentPhoto),
		string(mediadomain.PurposeDocument),
		string(mediadomain.PurposeImportFile),
	)
	defs["MediaPurpose"] = strEnum(
		string(mediadomain.PurposeItemPhoto),
		string(mediadomain.PurposeIncidentPhoto),
		string(mediadomain.PurposeDocument),
		string(mediadomain.PurposeImportFile),
		string(mediadomain.PurposeExportReport),
	)
	defs["MediaStatus"] = strEnum(string(mediadomain.StatusPendingUpload), string(mediadomain.StatusReady), string(mediadomain.StatusDeleted))
	defs["StarterTemplateProfile"] = strEnum(
		string(invdomain.TemplateProfileGeneral),
		string(invdomain.TemplateProfileHardwareStore),
		string(invdomain.TemplateProfileGrocery),
		string(invdomain.TemplateProfilePharmacy),
		string(invdomain.TemplateProfileSpareParts),
	)
	defs["IncidentType"] = strEnum(
		string(invdomain.IncidentDamaged),
		string(invdomain.IncidentMissingBarcode),
		string(invdomain.IncidentUnlistedItem),
		string(invdomain.IncidentQuantityMismatch),
		string(invdomain.IncidentExpired),
		string(invdomain.IncidentUnknownRFIDTag),
	)
	defs["IncidentStatus"] = strEnum(string(invdomain.IncidentStatusOpen), string(invdomain.IncidentStatusResolved), string(invdomain.IncidentStatusDismissed))
	defs["ABCScope"] = strEnum(string(invdomain.ABCScopeAll), string(invdomain.ABCScopeA), string(invdomain.ABCScopeB), string(invdomain.ABCScopeC))
	defs["CycleCountStatus"] = strEnum(string(invdomain.CycleCountInProgress), string(invdomain.CycleCountCompleted), string(invdomain.CycleCountCancelled))
	defs["CycleCountLineResolution"] = strEnum(
		string(invdomain.CycleCountLineUnchanged),
		string(invdomain.CycleCountLineAdjusted),
		string(invdomain.CycleCountLinePendingBatchIntake),
		string(invdomain.CycleCountLineIncident),
	)
	defs["RestockOrderStatus"] = strEnum(
		string(invdomain.RestockStatusDraft),
		string(invdomain.RestockStatusSent),
		string(invdomain.RestockStatusReceiving),
		string(invdomain.RestockStatusReceived),
		string(invdomain.RestockStatusCancelled),
	)
	defs["ScanDirection"] = strEnum(
		string(rfiddomain.DirectionIn),
		string(rfiddomain.DirectionOut),
		string(rfiddomain.DirectionTransfer),
		string(rfiddomain.DirectionCycleCount),
	)
	defs["ScanSessionStatus"] = strEnum(
		string(rfiddomain.ScanStatusReceived),
		string(rfiddomain.ScanStatusProcessed),
		string(rfiddomain.ScanStatusPartialError),
	)
	defs["ABCClass"] = strEnum(string(analyticsdomain.ABCClassA), string(analyticsdomain.ABCClassB), string(analyticsdomain.ABCClassC))
	defs["SyncConflictResolution"] = strEnum(string(syncdomain.ResolutionRetry), string(syncdomain.ResolutionDiscard))

	// Media
	defs["PresignUploadRequest"] = objSchema(map[string]any{
		"mediaId":  nullable(refDef("UUIDv7")),
		"purpose":  refDef("ClientUploadMediaPurpose"),
		"mimeType": strProp(1, 128),
		"byteSize": intProp(1, 26214400),
		"sha256":   nullable(map[string]any{"type": "string", "minLength": 64, "maxLength": 64, "pattern": "^[0-9a-fA-F]{64}$"}),
	}, "purpose", "mimeType", "byteSize")
	defs["PresignUploadResponse"] = objSchema(map[string]any{
		"mediaId":         refDef("UUIDv7"),
		"uploadUrl":       strProp(1, 2048),
		"expiresAt":       refDef("RFC3339UTC"),
		"requiredHeaders": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
	}, "mediaId", "uploadUrl", "expiresAt", "requiredHeaders")
	defs["MediaAsset"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"purpose":         refDef("MediaPurpose"),
		"mimeType":        strProp(1, 128),
		"byteSize":        int64Prop(1),
		"sha256":          nullable(strProp(64, 64)),
		"status":          refDef("MediaStatus"),
		"createdByUserId": refDef("UUIDv7"),
		"confirmedAt":     nullable(refDef("RFC3339UTC")),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
	}, "id", "workspaceId", "purpose", "mimeType", "byteSize", "status", "createdByUserId", "createdAt", "updatedAt")
	defs["PresignDownloadResponse"] = objSchema(map[string]any{
		"mediaId":     refDef("UUIDv7"),
		"downloadUrl": strProp(1, 2048),
		"expiresAt":   refDef("RFC3339UTC"),
	}, "mediaId", "downloadUrl", "expiresAt")

	// Alerts & Starter Templates
	defs["AlertsSummary"] = objSchema(map[string]any{
		"outOfStockCount":    intProp(0, invdomain.MaxInt32Qty),
		"lowStockCount":      intProp(0, invdomain.MaxInt32Qty),
		"expiredCount":       intProp(0, invdomain.MaxInt32Qty),
		"expiring30dCount":   intProp(0, invdomain.MaxInt32Qty),
		"openIncidentsCount": intProp(0, invdomain.MaxInt32Qty),
		"pendingReviewCount": intProp(0, invdomain.MaxInt32Qty),
	}, "outOfStockCount", "lowStockCount", "expiredCount", "expiring30dCount", "openIncidentsCount", "pendingReviewCount")
	defs["ApplyTemplateResponse"] = objSchema(map[string]any{
		"profile":                refDef("StarterTemplateProfile"),
		"defaultLocationCreated": map[string]any{"type": "boolean"},
		"itemsCreated":           intProp(0, invdomain.MaxInt32Qty),
		"itemsSkipped":           intProp(0, invdomain.MaxInt32Qty),
		"uomsCreated":            intProp(0, invdomain.MaxInt32Qty),
		"locations":              arrOf(refDef("Location")),
		"items":                  arrOf(refDef("ItemWithUOMs")),
	}, "profile", "defaultLocationCreated", "itemsCreated", "itemsSkipped", "uomsCreated", "locations", "items")
	defs["SyncApplyStarterTemplatePayload"] = objSchema(map[string]any{
		"profile": refDef("StarterTemplateProfile"),
	}, "profile")

	// Incidents
	defs["Incident"] = objSchema(map[string]any{
		"id":               refDef("UUIDv7"),
		"workspaceId":      refDef("UUIDv7"),
		"incidentType":     refDef("IncidentType"),
		"itemId":           refDef("UUIDv7"),
		"locationId":       refDef("UUIDv7"),
		"restockOrderId":   refDef("UUIDv7"),
		"batchId":          refDef("UUIDv7"),
		"scanSessionId":    refDef("UUIDv7"),
		"unknownEpc":       strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"photoMediaId":     refDef("UUIDv7"),
		"notes":            strProp(1, invdomain.MaxNotesBytes),
		"status":           refDef("IncidentStatus"),
		"actorUserId":      refDef("UUIDv7"),
		"resolvedByUserId": refDef("UUIDv7"),
		"createdAt":        refDef("RFC3339UTC"),
		"resolvedAt":       refDef("RFC3339UTC"),
	}, "id", "workspaceId", "incidentType", "status", "createdAt")
	defs["IncidentListResponse"] = pagedListSchema("Incident")
	createIncidentProps := map[string]any{
		"id":             nullable(refDef("UUIDv7")),
		"incidentType":   refDef("IncidentType"),
		"itemId":         nullable(refDef("UUIDv7")),
		"locationId":     nullable(refDef("UUIDv7")),
		"restockOrderId": nullable(refDef("UUIDv7")),
		"batchId":        nullable(refDef("UUIDv7")),
		"scanSessionId":  nullable(refDef("UUIDv7")),
		"unknownEpc":     nullable(strProp(1, rfiddomain.MaxRFIDEPCBytes)),
		"photoMediaId":   nullable(refDef("UUIDv7")),
		"notes":          nullable(strProp(1, invdomain.MaxNotesBytes)),
	}
	defs["CreateIncidentRequest"] = objSchema(copyProps(createIncidentProps), "incidentType")
	defs["SyncCreateIncidentPayload"] = objSchema(createIncidentProps, "incidentType")
	resolveIncidentProps := map[string]any{
		"status": strEnum(string(invdomain.IncidentStatusResolved), string(invdomain.IncidentStatusDismissed)),
		"notes":  nullable(strProp(1, invdomain.MaxNotesBytes)),
	}
	defs["ResolveIncidentRequest"] = objSchema(copyProps(resolveIncidentProps), "status")
	syncResolveIncidentProps := copyProps(resolveIncidentProps)
	syncResolveIncidentProps["incidentId"] = refDef("UUIDv7")
	defs["SyncResolveIncidentPayload"] = objSchema(syncResolveIncidentProps, "incidentId", "status")

	// Cycle Counts
	defs["CycleCount"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"locationId":      refDef("UUIDv7"),
		"abcScope":        refDef("ABCScope"),
		"status":          refDef("CycleCountStatus"),
		"startedByUserId": refDef("UUIDv7"),
		"completedAt":     refDef("RFC3339UTC"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "abcScope", "status", "startedByUserId", "createdAt", "updatedAt", "version")
	defs["CycleCountLine"] = objSchema(map[string]any{
		"id":                refDef("UUIDv7"),
		"workspaceId":       refDef("UUIDv7"),
		"cycleCountId":      refDef("UUIDv7"),
		"itemId":            refDef("UUIDv7"),
		"locationId":        refDef("UUIDv7"),
		"systemQtySnapshot": intProp(0, invdomain.MaxInt32Qty),
		"countedQty":        intProp(0, invdomain.MaxInt32Qty),
		"delta":             intProp(-invdomain.MaxInt32Qty, invdomain.MaxInt32Qty),
		"resolution":        refDef("CycleCountLineResolution"),
	}, "id", "workspaceId", "cycleCountId", "itemId", "locationId", "systemQtySnapshot", "countedQty", "delta", "resolution")
	defs["CycleCountWithLines"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"locationId":      refDef("UUIDv7"),
		"abcScope":        refDef("ABCScope"),
		"status":          refDef("CycleCountStatus"),
		"startedByUserId": refDef("UUIDv7"),
		"completedAt":     refDef("RFC3339UTC"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
		"lines":           arrOf(refDef("CycleCountLine")),
		"movements":       arrOf(refDef("Movement")),
	}, "id", "workspaceId", "abcScope", "status", "startedByUserId", "createdAt", "updatedAt", "version", "lines", "movements")
	defs["StartCycleCountRequest"] = objSchema(map[string]any{
		"id":         nullable(refDef("UUIDv7")),
		"locationId": nullable(refDef("UUIDv7")),
		"abcScope":   nullable(refDef("ABCScope")),
	})
	defs["CycleCountLineInput"] = objSchema(map[string]any{
		"id":            nullable(refDef("UUIDv7")),
		"itemId":        refDef("UUIDv7"),
		"locationId":    nullable(refDef("UUIDv7")),
		"countedQty":    intProp(0, invdomain.MaxInt32Qty),
		"captureMethod": nullable(refDef("CaptureMethod")),
	}, "itemId", "countedQty")
	defs["SubmitCycleCountRequest"] = objSchema(map[string]any{
		"lines":       map[string]any{"type": "array", "items": refDef("CycleCountLineInput"), "minItems": 1},
		"reason":      nullable(strProp(1, invdomain.MaxReasonBytes)),
		"operationId": nullable(refDef("UUIDv7")),
	}, "lines")
	defs["SyncSubmitCycleCountPayload"] = objSchema(map[string]any{
		"cycleCountId": refDef("UUIDv7"),
		"locationId":   nullable(refDef("UUIDv7")),
		"abcScope":     nullable(refDef("ABCScope")),
		"reason":       nullable(strProp(1, invdomain.MaxReasonBytes)),
		"lines":        map[string]any{"type": "array", "items": refDef("CycleCountLineInput"), "minItems": 1},
	}, "cycleCountId", "lines")

	// Restock & Blind Receiving
	defs["RestockSuggestionItem"] = objSchema(map[string]any{
		"itemId":            refDef("UUIDv7"),
		"sku":               strProp(1, invdomain.MaxSKUBytes),
		"name":              strProp(1, invdomain.MaxNameBytes),
		"baseUnit":          refDef("BaseUnit"),
		"defaultLocationId": refDef("UUIDv7"),
		"currentQty":        int64Prop(0),
		"minStock":          intProp(0, invdomain.MaxInt32Qty),
		"parLevel":          intProp(0, invdomain.MaxInt32Qty),
		"suggestedQty":      intProp(1, invdomain.MaxInt32Qty),
	}, "itemId", "name", "baseUnit", "currentQty", "minStock", "parLevel", "suggestedQty")
	defs["RestockSuggestionGroup"] = objSchema(map[string]any{
		"supplierId":      refDef("UUIDv7"),
		"supplierName":    strProp(1, invdomain.MaxNameBytes),
		"phoneCode":       strProp(1, 16),
		"phone":           strProp(1, invdomain.MaxPhoneBytes),
		"avgLeadTimeDays": intProp(0, invdomain.MaxInt32Qty),
		"items":           arrOf(refDef("RestockSuggestionItem")),
	}, "items")
	defs["RestockSuggestionsResponse"] = objSchema(map[string]any{
		"groups": arrOf(refDef("RestockSuggestionGroup")),
	}, "groups")
	defs["RestockOrder"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"supplierId":      refDef("UUIDv7"),
		"status":          refDef("RestockOrderStatus"),
		"blindReceiving":  map[string]any{"type": "boolean"},
		"notes":           strProp(1, invdomain.MaxNotesBytes),
		"orderedAt":       refDef("RFC3339UTC"),
		"receivedAt":      refDef("RFC3339UTC"),
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "status", "blindReceiving", "createdByUserId", "createdAt", "updatedAt", "version")
	defs["RestockOrderItem"] = objSchema(map[string]any{
		"id":                    refDef("UUIDv7"),
		"workspaceId":           refDef("UUIDv7"),
		"orderId":               refDef("UUIDv7"),
		"itemId":                refDef("UUIDv7"),
		"destinationLocationId": refDef("UUIDv7"),
		"requestedQty":          intProp(1, invdomain.MaxInt32Qty),
		"countedQty":            intProp(0, invdomain.MaxInt32Qty),
		"receivedQty":           intProp(0, invdomain.MaxInt32Qty),
		"discrepancyQty":        intProp(-invdomain.MaxInt32Qty, invdomain.MaxInt32Qty),
		"unitCost":              refDef("DecimalMoney"),
		"currency":              refDef("CurrencyISO4217"),
		"batchCode":             strProp(1, invdomain.MaxCodeBytes),
		"expiresAt":             refDef("CivilDate"),
	}, "id", "workspaceId", "orderId", "itemId", "requestedQty", "receivedQty")
	defs["RestockOrderWithItems"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"supplierId":      refDef("UUIDv7"),
		"status":          refDef("RestockOrderStatus"),
		"blindReceiving":  map[string]any{"type": "boolean"},
		"notes":           strProp(1, invdomain.MaxNotesBytes),
		"orderedAt":       refDef("RFC3339UTC"),
		"receivedAt":      refDef("RFC3339UTC"),
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
		"items":           arrOf(refDef("RestockOrderItem")),
	}, "id", "workspaceId", "status", "blindReceiving", "createdByUserId", "createdAt", "updatedAt", "version", "items")
	defs["RestockOrderListResponse"] = pagedListSchema("RestockOrderWithItems")
	defs["RestockOrderItemInput"] = objSchema(map[string]any{
		"id":                    nullable(refDef("UUIDv7")),
		"itemId":                refDef("UUIDv7"),
		"destinationLocationId": nullable(refDef("UUIDv7")),
		"requestedQty":          intProp(1, invdomain.MaxInt32Qty),
		"unitCost":              nullable(refDef("DecimalMoney")),
		"currency":              nullable(refDef("CurrencyISO4217")),
		"batchCode":             nullable(strProp(1, invdomain.MaxCodeBytes)),
		"expiresAt":             nullable(refDef("CivilDate")),
	}, "itemId", "requestedQty")
	defs["CreateRestockOrderRequest"] = objSchema(map[string]any{
		"id":             nullable(refDef("UUIDv7")),
		"supplierId":     nullable(refDef("UUIDv7")),
		"blindReceiving": nullable(map[string]any{"type": "boolean"}),
		"notes":          nullable(strProp(1, invdomain.MaxNotesBytes)),
		"items":          map[string]any{"type": "array", "items": refDef("RestockOrderItemInput"), "minItems": 1},
	}, "items")
	defs["UpdateRestockOrderRequest"] = objSchema(map[string]any{
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
		"supplierId":      nullable(refDef("UUIDv7")),
		"blindReceiving":  map[string]any{"type": "boolean"},
		"notes":           nullable(strProp(1, invdomain.MaxNotesBytes)),
		"status":          strEnum(string(invdomain.RestockStatusDraft), string(invdomain.RestockStatusCancelled)),
		"items":           map[string]any{"type": "array", "items": refDef("RestockOrderItemInput"), "minItems": 1},
	}, "expectedVersion")
	defs["SyncUpsertRestockOrderPayload"] = objSchema(map[string]any{
		"orderId":         refDef("UUIDv7"),
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
		"supplierId":      nullable(refDef("UUIDv7")),
		"blindReceiving":  nullable(map[string]any{"type": "boolean"}),
		"notes":           nullable(strProp(1, invdomain.MaxNotesBytes)),
		"status":          nullable(strEnum(string(invdomain.RestockStatusDraft), string(invdomain.RestockStatusCancelled))),
		"items":           map[string]any{"type": "array", "items": refDef("RestockOrderItemInput"), "minItems": 1},
	}, "orderId")
	defs["SendRestockOrderRequest"] = objSchema(map[string]any{
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
	})
	defs["SyncSendRestockOrderPayload"] = objSchema(map[string]any{
		"orderId":         refDef("UUIDv7"),
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
	}, "orderId")
	defs["ReceiveRestockLineInput"] = objSchema(map[string]any{
		"orderItemId":           nullable(refDef("UUIDv7")),
		"itemId":                nullable(refDef("UUIDv7")),
		"destinationLocationId": nullable(refDef("UUIDv7")),
		"countedQty":            nullable(intProp(0, invdomain.MaxInt32Qty)),
		"receivedQty":           nullable(intProp(0, invdomain.MaxInt32Qty)),
		"captureMethod":         nullable(refDef("CaptureMethod")),
		"unitCost":              nullable(refDef("DecimalMoney")),
		"currency":              nullable(refDef("CurrencyISO4217")),
		"batchCode":             nullable(strProp(1, invdomain.MaxCodeBytes)),
		"expiresAt":             nullable(refDef("CivilDate")),
		"operationId":           nullable(refDef("UUIDv7")),
	})
	defs["ReceiveRestockOrderRequest"] = objSchema(map[string]any{
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
		"lines":           map[string]any{"type": "array", "items": refDef("ReceiveRestockLineInput"), "minItems": 1},
		"operationId":     nullable(refDef("UUIDv7")),
	}, "lines")
	defs["SyncReceiveRestockOrderPayload"] = objSchema(map[string]any{
		"orderId":         refDef("UUIDv7"),
		"expectedVersion": nullable(intProp(1, invdomain.MaxInt32Qty)),
		"lines":           map[string]any{"type": "array", "items": refDef("ReceiveRestockLineInput"), "minItems": 1},
	}, "orderId", "lines")
	defs["ReceiveRestockOrderResult"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"supplierId":      refDef("UUIDv7"),
		"status":          refDef("RestockOrderStatus"),
		"blindReceiving":  map[string]any{"type": "boolean"},
		"notes":           strProp(1, invdomain.MaxNotesBytes),
		"orderedAt":       refDef("RFC3339UTC"),
		"receivedAt":      refDef("RFC3339UTC"),
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
		"version":         intProp(1, invdomain.MaxInt32Qty),
		"items":           arrOf(refDef("RestockOrderItem")),
		"movements":       arrOf(refDef("Movement")),
		"incidents":       arrOf(refDef("Incident")),
	}, "id", "workspaceId", "status", "blindReceiving", "createdByUserId", "createdAt", "updatedAt", "version", "items", "movements", "incidents")

	// RFID & External Scan Sessions
	defs["RFIDTag"] = objSchema(map[string]any{
		"id":          refDef("UUIDv7"),
		"workspaceId": refDef("UUIDv7"),
		"epc":         strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":         strProp(1, rfiddomain.MaxRFIDTIDBytes),
		"tagType":     refDef("RFIDTagType"),
		"targetType":  refDef("RFIDTargetType"),
		"itemId":      refDef("UUIDv7"),
		"itemUomId":   refDef("UUIDv7"),
		"batchId":     refDef("UUIDv7"),
		"locationId":  refDef("UUIDv7"),
		"status":      refDef("RFIDTagStatus"),
		"assignedAt":  refDef("RFC3339UTC"),
		"lastSeenAt":  refDef("RFC3339UTC"),
		"createdAt":   refDef("RFC3339UTC"),
		"updatedAt":   refDef("RFC3339UTC"),
		"version":     intProp(1, invdomain.MaxInt32Qty),
	}, "id", "workspaceId", "epc", "tagType", "targetType", "status", "assignedAt", "createdAt", "updatedAt", "version")
	defs["CreateRFIDTagRequest"] = objSchema(map[string]any{
		"id":         nullable(refDef("UUIDv7")),
		"epc":        strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":        nullable(strProp(1, rfiddomain.MaxRFIDTIDBytes)),
		"tagType":    refDef("RFIDTagType"),
		"targetType": refDef("RFIDTargetType"),
		"itemId":     nullable(refDef("UUIDv7")),
		"itemUomId":  nullable(refDef("UUIDv7")),
		"batchId":    nullable(refDef("UUIDv7")),
		"locationId": nullable(refDef("UUIDv7")),
		"status":     nullable(refDef("RFIDTagStatus")),
	}, "epc", "tagType", "targetType")
	defs["SyncRegisterRfidTagPayload"] = objSchema(map[string]any{
		"id":         nullable(refDef("UUIDv7")),
		"epc":        strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":        nullable(strProp(1, rfiddomain.MaxRFIDTIDBytes)),
		"tagType":    refDef("RFIDTagType"),
		"targetType": refDef("RFIDTargetType"),
		"itemId":     nullable(refDef("UUIDv7")),
		"itemUomId":  nullable(refDef("UUIDv7")),
		"batchId":    nullable(refDef("UUIDv7")),
		"locationId": nullable(refDef("UUIDv7")),
		"status":     nullable(refDef("RFIDTagStatus")),
	}, "epc", "tagType", "targetType")
	defs["UpdateRFIDTagRequest"] = objSchemaMinProps(map[string]any{
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
		"epc":             strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":             nullable(strProp(1, rfiddomain.MaxRFIDTIDBytes)),
		"tagType":         refDef("RFIDTagType"),
		"targetType":      refDef("RFIDTargetType"),
		"itemId":          nullable(refDef("UUIDv7")),
		"itemUomId":       nullable(refDef("UUIDv7")),
		"batchId":         nullable(refDef("UUIDv7")),
		"locationId":      nullable(refDef("UUIDv7")),
		"status":          refDef("RFIDTagStatus"),
	}, 2, "expectedVersion")
	defs["SyncUpdateRfidTagPayload"] = objSchemaMinProps(map[string]any{
		"tagId":           refDef("UUIDv7"),
		"expectedVersion": intProp(1, invdomain.MaxInt32Qty),
		"epc":             strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":             nullable(strProp(1, rfiddomain.MaxRFIDTIDBytes)),
		"tagType":         refDef("RFIDTagType"),
		"targetType":      refDef("RFIDTargetType"),
		"itemId":          nullable(refDef("UUIDv7")),
		"itemUomId":       nullable(refDef("UUIDv7")),
		"batchId":         nullable(refDef("UUIDv7")),
		"locationId":      nullable(refDef("UUIDv7")),
		"status":          refDef("RFIDTagStatus"),
	}, 3, "tagId", "expectedVersion")
	defs["ScanReadInput"] = objSchema(map[string]any{
		"epc":    strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"tid":    nullable(strProp(1, rfiddomain.MaxRFIDTIDBytes)),
		"rssi":   nullable(intProp(-150, 50)),
		"seenAt": nullable(refDef("RFC3339UTC")),
	}, "epc")
	defs["IngestScanSessionRequest"] = objSchema(map[string]any{
		"operationId":      nullable(refDef("UUIDv7")),
		"sourceApp":        strProp(1, 120),
		"readerId":         strProp(1, 120),
		"antennaId":        nullable(strProp(1, 120)),
		"captureMethod":    nullable(refDef("ScanCaptureMethod")),
		"direction":        refDef("ScanDirection"),
		"locationId":       refDef("UUIDv7"),
		"targetLocationId": nullable(refDef("UUIDv7")),
		"capturedAt":       nullable(refDef("RFC3339UTC")),
		"reads":            map[string]any{"type": "array", "items": refDef("ScanReadInput"), "minItems": 1, "maxItems": rfiddomain.MaxReadsPerBurst},
	}, "sourceApp", "readerId", "direction", "locationId", "reads")
	defs["ScanMovementCreated"] = objSchema(map[string]any{
		"movementId": refDef("UUIDv7"),
		"itemId":     refDef("UUIDv7"),
		"rfidTagId":  refDef("UUIDv7"),
		"qtyDelta":   intProp(-invdomain.MaxInt32Qty, invdomain.MaxInt32Qty),
	}, "movementId", "itemId", "qtyDelta")
	defs["UnknownTagIncident"] = objSchema(map[string]any{
		"epc":        strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"incidentId": refDef("UUIDv7"),
	}, "epc", "incidentId")
	defs["RejectedScanEvent"] = objSchema(map[string]any{
		"epc":       strProp(1, rfiddomain.MaxRFIDEPCBytes),
		"errorCode": refDef("ErrorCode"),
		"message":   strProp(1, 500),
	}, "epc", "errorCode", "message")
	defs["ScanSessionResult"] = objSchema(map[string]any{
		"sessionId":         refDef("UUIDv7"),
		"status":            refDef("ScanSessionStatus"),
		"rawTagCount":       intProp(0, invdomain.MaxInt32Qty),
		"deduplicatedCount": intProp(0, invdomain.MaxInt32Qty),
		"appliedCount":      intProp(0, invdomain.MaxInt32Qty),
		"unknownTagCount":   intProp(0, invdomain.MaxInt32Qty),
		"rejectedCount":     intProp(0, invdomain.MaxInt32Qty),
		"movementsCreated":  arrOf(refDef("ScanMovementCreated")),
		"unknownTags":       arrOf(refDef("UnknownTagIncident")),
		"rejectedTags":      arrOf(refDef("RejectedScanEvent")),
	}, "sessionId", "status", "rawTagCount", "deduplicatedCount", "appliedCount", "unknownTagCount", "movementsCreated", "unknownTags")

	// Analytics
	defs["WeeklyKPIs"] = objSchema(map[string]any{
		"currency":              refDef("CurrencyISO4217"),
		"daysOfInventoryOnHand": nullable(strProp(1, 32)),
		"categoryAStockoutPct":  strProp(1, 32),
		"deadStockCount":        intProp(0, invdomain.MaxInt32Qty),
		"deadStockValue":        refDef("DecimalAggregateMoney"),
		"gmroi":                 nullable(strProp(1, 32)),
		"costCoveragePct":       strProp(1, 32),
	}, "currency", "daysOfInventoryOnHand", "categoryAStockoutPct", "deadStockCount", "deadStockValue", "gmroi", "costCoveragePct")
	defs["ABCSKUEntry"] = objSchema(map[string]any{
		"itemId":               refDef("UUIDv7"),
		"sku":                  strProp(1, invdomain.MaxSKUBytes),
		"name":                 strProp(1, invdomain.MaxNameBytes),
		"category":             strProp(1, invdomain.MaxCategoryBytes),
		"class":                refDef("ABCClass"),
		"totalOutflowQty":      int64Prop(0),
		"consumptionValue":     refDef("DecimalAggregateMoney"),
		"valueSharePct":        strProp(1, 32),
		"cumulativeSharePct":   strProp(1, 32),
		"currentQty":           int64Prop(0),
		"minStock":             intProp(0, invdomain.MaxInt32Qty),
		"isStockoutOrLowStock": map[string]any{"type": "boolean"},
	}, "itemId", "name", "category", "class", "totalOutflowQty", "consumptionValue", "valueSharePct", "cumulativeSharePct", "currentQty", "minStock", "isStockoutOrLowStock")
	defs["ABCClassificationResult"] = objSchema(map[string]any{
		"windowDays":            intProp(90, 180),
		"currency":              refDef("CurrencyISO4217"),
		"totalConsumptionValue": refDef("DecimalAggregateMoney"),
		"totalSkus":             intProp(0, invdomain.MaxInt32Qty),
		"classACount":           intProp(0, invdomain.MaxInt32Qty),
		"classBCount":           intProp(0, invdomain.MaxInt32Qty),
		"classCCount":           intProp(0, invdomain.MaxInt32Qty),
		"items":                 arrOf(refDef("ABCSKUEntry")),
	}, "windowDays", "currency", "totalConsumptionValue", "totalSkus", "classACount", "classBCount", "classCCount", "items")
	defs["ReplenishmentRecommendation"] = objSchema(map[string]any{
		"itemId":              refDef("UUIDv7"),
		"sku":                 strProp(1, invdomain.MaxSKUBytes),
		"name":                strProp(1, invdomain.MaxNameBytes),
		"category":            strProp(1, invdomain.MaxCategoryBytes),
		"dailyConsumption":    strProp(1, 32),
		"leadTimeDays":        intProp(0, invdomain.MaxInt32Qty),
		"safetyStockDays":     intProp(0, invdomain.MaxInt32Qty),
		"currentMinStock":     intProp(0, invdomain.MaxInt32Qty),
		"recommendedMinStock": intProp(0, invdomain.MaxInt32Qty),
		"currentParLevel":     intProp(0, invdomain.MaxInt32Qty),
		"currentQty":          int64Prop(0),
		"recommendedOrderQty": nullable(intProp(1, invdomain.MaxInt32Qty)),
	}, "itemId", "name", "category", "dailyConsumption", "leadTimeDays", "safetyStockDays", "currentMinStock", "recommendedMinStock", "currentParLevel", "currentQty", "recommendedOrderQty")
	defs["ReplenishmentRecommendationsResponse"] = objSchema(map[string]any{
		"items": arrOf(refDef("ReplenishmentRecommendation")),
	}, "items")

	// Sync Conflict Resolution
	defs["ResolveSyncConflictRequest"] = objSchema(map[string]any{
		"resolution":             refDef("SyncConflictResolution"),
		"note":                   nullable(strProp(1, 500)),
		"replacementOperationId": nullable(refDef("UUIDv7")),
	}, "resolution")
	defs["ResolveSyncConflictResult"] = objSchema(map[string]any{
		"operationId":            refDef("UUIDv7"),
		"action":                 strProp(1, 80),
		"status":                 refDef("SyncReceiptStatus"),
		"resolution":             refDef("SyncConflictResolution"),
		"note":                   strProp(1, 500),
		"resolvedByUserId":       refDef("UUIDv7"),
		"resolvedAt":             refDef("RFC3339UTC"),
		"replacementOperationId": refDef("UUIDv7"),
		"pendingReviewCount":     intProp(0, invdomain.MaxInt32Qty),
	}, "operationId", "action", "status", "resolution", "resolvedByUserId", "resolvedAt", "pendingReviewCount")

	// Phase 3 Exports & Imports Enums
	defs["ExportReportKind"] = strEnum(
		string(exportsdomain.ReportInventoryStock),
		string(exportsdomain.ReportKardexMovements),
		string(exportsdomain.ReportCatalogVisual),
		string(exportsdomain.ReportABCClassification),
		string(exportsdomain.ReportReplenishment),
		string(exportsdomain.ReportWeeklyKPIs),
	)
	defs["ExportFormat"] = strEnum(
		string(exportsdomain.FormatXLSX),
		string(exportsdomain.FormatCSV),
		string(exportsdomain.FormatPDF),
	)
	defs["ExportJobStatus"] = strEnum(
		string(exportsdomain.JobStatusQueued),
		string(exportsdomain.JobStatusRunning),
		string(exportsdomain.JobStatusCompleted),
		string(exportsdomain.JobStatusFailed),
	)
	defs["CSVDelimiter"] = strEnum(
		string(exportsdomain.DelimiterComma),
		string(exportsdomain.DelimiterSemicolon),
	)
	defs["LabelPreset"] = strEnum(
		string(exportsdomain.LabelPresetA4Grid),
		string(exportsdomain.LabelPresetLetterGrid),
		string(exportsdomain.LabelPresetThermal50x30),
		string(exportsdomain.LabelPresetThermal100x50),
	)
	defs["ImportEntityKind"] = strEnum(
		string(importsdomain.EntityLocations),
		string(importsdomain.EntitySuppliers),
		string(importsdomain.EntityItems),
		string(importsdomain.EntityItemUOMs),
		string(importsdomain.EntityRFIDTags),
		string(importsdomain.EntityInitialStock),
	)
	defs["ImportFileFormat"] = strEnum(
		string(importsdomain.FormatXLSX),
		string(importsdomain.FormatCSV),
	)
	defs["ImportMode"] = strEnum(
		string(importsdomain.ImportModeCreateOnly),
		string(importsdomain.ImportModeUpsert),
	)
	defs["ImportCommitPolicy"] = strEnum(
		string(importsdomain.PolicyAllOrNothing),
		string(importsdomain.PolicyValidOnly),
	)
	defs["ImportDateFormat"] = strEnum(
		string(importsdomain.DateFormatISO),
		string(importsdomain.DateFormatDMY),
		string(importsdomain.DateFormatMDY),
	)
	defs["ImportDecimalFormat"] = strEnum(
		string(importsdomain.DecimalDot),
		string(importsdomain.DecimalComma),
	)
	defs["ImportJobStatus"] = strEnum(
		string(importsdomain.JobStatusUploaded),
		string(importsdomain.JobStatusPreviewed),
		string(importsdomain.JobStatusValidated),
		string(importsdomain.JobStatusCommitting),
		string(importsdomain.JobStatusCompleted),
		string(importsdomain.JobStatusCompletedWithErrors),
		string(importsdomain.JobStatusFailed),
	)
	defs["ImportRowStatus"] = strEnum(
		string(importsdomain.RowStatusPending),
		string(importsdomain.RowStatusValid),
		string(importsdomain.RowStatusError),
		string(importsdomain.RowStatusCommitted),
		string(importsdomain.RowStatusSkipped),
	)

	// Exports DTOs
	defs["RenderLabelsPDFRequest"] = objSchema(map[string]any{
		"preset":      refDef("LabelPreset"),
		"itemIds":     arrOf(refDef("UUIDv7")),
		"locationIds": arrOf(refDef("UUIDv7")),
	})
	defs["CreateExportRequest"] = objSchema(map[string]any{
		"reportKind": refDef("ExportReportKind"),
		"format":     refDef("ExportFormat"),
		"delimiter":  nullable(refDef("CSVDelimiter")),
		"windowDays": nullable(map[string]any{"type": "integer", "enum": []int{90, 180}}),
		"from":       nullable(refDef("RFC3339UTC")),
		"to":         nullable(refDef("RFC3339UTC")),
	}, "reportKind", "format")
	defs["ExportJob"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"reportKind":      refDef("ExportReportKind"),
		"format":          refDef("ExportFormat"),
		"params":          map[string]any{"type": "object", "additionalProperties": true},
		"status":          refDef("ExportJobStatus"),
		"resultMediaId":   nullable(refDef("UUIDv7")),
		"rowCount":        intProp(0, invdomain.MaxInt32Qty),
		"errorMessage":    nullable(strProp(1, 1000)),
		"createdByUserId": refDef("UUIDv7"),
		"startedAt":       nullable(refDef("RFC3339UTC")),
		"finishedAt":      nullable(refDef("RFC3339UTC")),
		"expiresAt":       nullable(refDef("RFC3339UTC")),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
	}, "id", "workspaceId", "reportKind", "format", "params", "status", "rowCount", "createdByUserId", "createdAt", "updatedAt")

	// Imports & Mapping Templates DTOs
	defs["CreateImportJobRequest"] = objSchema(map[string]any{
		"entityKind":        refDef("ImportEntityKind"),
		"sourceMediaId":     refDef("UUIDv7"),
		"fileFormat":        refDef("ImportFileFormat"),
		"sheetName":         nullable(strProp(1, 128)),
		"headerRow":         intProp(0, 20),
		"delimiter":         nullable(strEnum(",", ";", "\t")),
		"mappingTemplateId": nullable(refDef("UUIDv7")),
		"mapping":           map[string]any{"type": "object", "additionalProperties": strProp(1, 128)},
	}, "entityKind", "sourceMediaId", "fileFormat")
	defs["ValidateImportJobRequest"] = objSchema(map[string]any{
		"sheetName":     nullable(strProp(1, 128)),
		"headerRow":     nullable(intProp(1, 20)),
		"delimiter":     nullable(strEnum(",", ";", "\t")),
		"importMode":    nullable(refDef("ImportMode")),
		"commitPolicy":  nullable(refDef("ImportCommitPolicy")),
		"dateFormat":    nullable(refDef("ImportDateFormat")),
		"decimalFormat": nullable(refDef("ImportDecimalFormat")),
		"mapping":       map[string]any{"type": "object", "additionalProperties": strProp(1, 128)},
	})
	defs["ImportJob"] = objSchema(map[string]any{
		"id":                 refDef("UUIDv7"),
		"workspaceId":        refDef("UUIDv7"),
		"entityKind":         refDef("ImportEntityKind"),
		"sourceMediaId":      refDef("UUIDv7"),
		"errorReportMediaId": nullable(refDef("UUIDv7")),
		"fileFormat":         refDef("ImportFileFormat"),
		"sheetName":          nullable(strProp(1, 128)),
		"headerRow":          intProp(1, 20),
		"encodingUsed":       strProp(1, 32),
		"delimiterUsed":      nullable(strEnum(",", ";", "\t")),
		"importMode":         refDef("ImportMode"),
		"commitPolicy":       refDef("ImportCommitPolicy"),
		"dateFormat":         refDef("ImportDateFormat"),
		"decimalFormat":      refDef("ImportDecimalFormat"),
		"mapping":            map[string]any{"type": "object", "additionalProperties": strProp(1, 128)},
		"preview":            map[string]any{"type": "object", "additionalProperties": true},
		"warnings":           arrOf(strProp(0, 500)),
		"status":             refDef("ImportJobStatus"),
		"totalRows":          intProp(0, importsdomain.MaxRowsValidOnly),
		"validRows":          intProp(0, importsdomain.MaxRowsValidOnly),
		"errorRows":          intProp(0, importsdomain.MaxRowsValidOnly),
		"committedRows":      intProp(0, importsdomain.MaxRowsValidOnly),
		"skippedRows":        intProp(0, importsdomain.MaxRowsValidOnly),
		"errorSummary":       nullable(strProp(1, 1000)),
		"createdByUserId":    refDef("UUIDv7"),
		"startedAt":          nullable(refDef("RFC3339UTC")),
		"finishedAt":         nullable(refDef("RFC3339UTC")),
		"createdAt":          refDef("RFC3339UTC"),
		"updatedAt":          refDef("RFC3339UTC"),
	}, "id", "workspaceId", "entityKind", "sourceMediaId", "fileFormat", "headerRow", "encodingUsed", "importMode", "commitPolicy", "dateFormat", "decimalFormat", "mapping", "preview", "warnings", "status", "totalRows", "validRows", "errorRows", "committedRows", "skippedRows", "createdByUserId", "createdAt", "updatedAt")
	defs["ImportJobRow"] = objSchema(map[string]any{
		"id":                refDef("UUIDv7"),
		"workspaceId":       refDef("UUIDv7"),
		"importJobId":       refDef("UUIDv7"),
		"rowNumber":         intProp(1, importsdomain.MaxRowsValidOnly),
		"rowOperationId":    refDef("UUIDv7"),
		"rowStatus":         refDef("ImportRowStatus"),
		"naturalKey":        nullable(strProp(1, 255)),
		"raw":               map[string]any{"type": "object", "additionalProperties": true},
		"normalized":        map[string]any{"type": "object", "additionalProperties": true},
		"errors":            arrOf(strProp(1, 500)),
		"committedEntityId": nullable(refDef("UUIDv7")),
		"createdAt":         refDef("RFC3339UTC"),
		"updatedAt":         refDef("RFC3339UTC"),
	}, "id", "workspaceId", "importJobId", "rowNumber", "rowOperationId", "rowStatus", "raw", "errors", "createdAt", "updatedAt")
	defs["ImportJobDetail"] = objSchema(map[string]any{
		"job":       refDef("ImportJob"),
		"errorRows": arrOf(refDef("ImportJobRow")),
	}, "job")
	defs["ImportMappingTemplate"] = objSchema(map[string]any{
		"id":              refDef("UUIDv7"),
		"workspaceId":     refDef("UUIDv7"),
		"entityKind":      refDef("ImportEntityKind"),
		"name":            strProp(1, 120),
		"mapping":         map[string]any{"type": "object", "additionalProperties": strProp(1, 128)},
		"options":         map[string]any{"type": "object", "additionalProperties": true},
		"createdByUserId": refDef("UUIDv7"),
		"createdAt":       refDef("RFC3339UTC"),
		"updatedAt":       refDef("RFC3339UTC"),
	}, "id", "workspaceId", "entityKind", "name", "mapping", "options", "createdByUserId", "createdAt", "updatedAt")
	defs["CreateMappingTemplateRequest"] = objSchema(map[string]any{
		"entityKind": refDef("ImportEntityKind"),
		"name":       strProp(1, 120),
		"mapping":    map[string]any{"type": "object", "additionalProperties": strProp(1, 128)},
		"options":    map[string]any{"type": "object", "additionalProperties": true},
	}, "entityKind", "name", "mapping")
	defs["MappingTemplateListResponse"] = objSchema(map[string]any{
		"items": arrOf(refDef("ImportMappingTemplate")),
	}, "items")

	return defs
}

func locationProps() map[string]any {
	return map[string]any{
		"id":           refDef("UUIDv7"),
		"workspaceId":  refDef("UUIDv7"),
		"parentId":     refDef("UUIDv7"),
		"name":         strProp(1, invdomain.MaxNameBytes),
		"code":         strProp(1, invdomain.MaxCodeBytes),
		"locationType": refDef("LocationType"),
		"locationRole": refDef("LocationRole"),
		"qrToken":      strProp(1, invdomain.MaxQRTokenBytes),
		"rfidEpc":      strProp(1, invdomain.MaxRFIDEPCBytes),
		"mapX":         refDef("DecimalCoord"),
		"mapY":         refDef("DecimalCoord"),
		"status":       refDef("RecordStatus"),
		"createdAt":    refDef("RFC3339UTC"),
		"updatedAt":    refDef("RFC3339UTC"),
		"version":      intProp(1, invdomain.MaxInt32Qty),
	}
}

func itemResponseProps() map[string]any {
	return map[string]any{
		"id":                  refDef("UUIDv7"),
		"workspaceId":         refDef("UUIDv7"),
		"sku":                 strProp(1, invdomain.MaxSKUBytes),
		"barcode":             strProp(1, invdomain.MaxBarcodeBytes),
		"qrToken":             strProp(1, invdomain.MaxQRTokenBytes),
		"name":                strProp(1, invdomain.MaxNameBytes),
		"photoMediaId":        refDef("UUIDv7"),
		"templateItemCode":    strProp(1, invdomain.MaxTemplateItemCodeBytes),
		"itemKind":            refDef("ItemKind"),
		"category":            strProp(1, invdomain.MaxCategoryBytes),
		"customAttributes":    map[string]any{"type": "object", "additionalProperties": true},
		"baseUnit":            refDef("BaseUnit"),
		"packSizeNote":        strProp(1, invdomain.MaxPackSizeNoteBytes),
		"minStock":            intProp(0, invdomain.MaxInt32Qty),
		"parLevel":            intProp(0, invdomain.MaxInt32Qty),
		"safetyStockDays":     intProp(0, invdomain.MaxInt32Qty),
		"orderingCost":        refDef("DecimalMoney"),
		"holdingCostAnnual":   refDef("DecimalMoney"),
		"preferredSupplierId": refDef("UUIDv7"),
		"defaultLocationId":   refDef("UUIDv7"),
		"assetStatus":         refDef("AssetStatus"),
		"maintenanceNotes":    strProp(1, invdomain.MaxNotesBytes),
		"nextMaintenanceDate": refDef("CivilDate"),
		"lastUnitCost":        refDef("DecimalMoney"),
		"lastSalePrice":       refDef("DecimalMoney"),
		"currency":            refDef("CurrencyISO4217"),
		"notes":               strProp(1, invdomain.MaxNotesBytes),
		"status":              refDef("RecordStatus"),
		"createdAt":           refDef("RFC3339UTC"),
		"updatedAt":           refDef("RFC3339UTC"),
		"version":             intProp(1, invdomain.MaxInt32Qty),
	}
}

func strEnum(values ...string) map[string]any {
	return map[string]any{
		"type": "string",
		"enum": values,
	}
}

func refDef(name string) map[string]any {
	return map[string]any{"$ref": "#/$defs/" + name}
}

func nullable(schema map[string]any) map[string]any {
	return map[string]any{"anyOf": []any{schema, map[string]any{"type": "null"}}}
}

func strProp(minLen, maxLen int) map[string]any {
	m := map[string]any{"type": "string"}
	if minLen > 0 {
		m["minLength"] = minLen
	}
	if maxLen > 0 {
		m["maxLength"] = maxLen
	}
	return m
}

func intProp(minVal, maxVal int) map[string]any {
	return map[string]any{
		"type":    "integer",
		"minimum": minVal,
		"maximum": maxVal,
	}
}

func int64Prop(minVal int64) map[string]any {
	return map[string]any{
		"type":    "integer",
		"format":  "int64",
		"minimum": minVal,
	}
}

func arrOf(itemSchema map[string]any) map[string]any {
	return map[string]any{
		"type":  "array",
		"items": itemSchema,
	}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	out := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func objSchemaMinProps(props map[string]any, minProps int, required ...string) map[string]any {
	out := objSchema(props, required...)
	if minProps > 0 {
		out["minProperties"] = minProps
	}
	return out
}

func pagedListSchema(itemDef string) map[string]any {
	return objSchema(map[string]any{
		"items": arrOf(refDef(itemDef)),
		"total": intProp(0, invdomain.MaxInt32Qty),
		"page":  intProp(1, 1_000_000),
		"limit": intProp(1, 200),
	}, "items", "total", "page", "limit")
}

func copyProps(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
