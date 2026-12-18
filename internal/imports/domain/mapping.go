package domain

import (
	"strings"
	"unicode"
)

const customAttrPrefix = "custom_attributes."

// CanonicalFields returns the allowed target field names for entity (excluding opt-in custom_attributes.*).
func CanonicalFields(entity EntityKind) []string {
	switch entity {
	case EntityLocations:
		return []string{"code", "name", "location_type", "location_role", "parent_code", "qr_token", "rfid_epc", "map_x", "map_y", "status"}
	case EntitySuppliers:
		return []string{"name", "phone_code", "phone", "email", "avg_lead_time_days", "notes", "status"}
	case EntityItems:
		return []string{
			"sku", "barcode", "qr_token", "name", "item_kind", "category", "base_unit",
			"pack_size_note", "min_stock", "par_level", "safety_stock_days",
			"ordering_cost", "holding_cost_annual", "last_unit_cost", "last_sale_price", "currency",
			"preferred_supplier_name", "default_location_code",
			"asset_status", "maintenance_notes", "next_maintenance_date", "notes", "status",
		}
	case EntityItemUOMs:
		return []string{"item_sku", "item_barcode", "uom_code", "uom_label", "factor_to_base", "barcode", "usage_role"}
	case EntityRFIDTags:
		return []string{"epc", "tid", "tag_type", "target_type", "item_sku", "uom_code", "location_code", "batch_code", "status"}
	case EntityInitialStock:
		return []string{"item_sku", "item_barcode", "location_code", "qty", "batch_code", "expires_at", "unit_cost", "currency", "notes"}
	default:
		return nil
	}
}

// IsAllowedMappingTarget checks whether target is a canonical field for entity or an opt-in custom_attributes.<key> for items.
func IsAllowedMappingTarget(entity EntityKind, target string) bool {
	t := strings.TrimSpace(target)
	if t == "" {
		return false
	}
	if entity == EntityItems && strings.HasPrefix(t, customAttrPrefix) {
		key := strings.TrimSpace(strings.TrimPrefix(t, customAttrPrefix))
		return key != "" && !strings.ContainsAny(key, ". \t\r\n")
	}
	for _, f := range CanonicalFields(entity) {
		if f == t {
			return true
		}
	}
	return false
}

// NormalizeHeader strips accents, lowercases, and removes spaces/underscores/hyphens for tolerant header matching.
func NormalizeHeader(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		r = foldSpanishRune(r)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func foldSpanishRune(r rune) rune {
	switch r {
	case 'á', 'à', 'ä', 'â':
		return 'a'
	case 'é', 'è', 'ë', 'ê':
		return 'e'
	case 'í', 'ì', 'ï', 'î':
		return 'i'
	case 'ó', 'ò', 'ö', 'ô':
		return 'o'
	case 'ú', 'ù', 'ü', 'û':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	default:
		return r
	}
}

var entitySynonyms = map[EntityKind]map[string]string{
	EntityLocations: {
		"code": "code", "codigo": "code", "codubicacion": "code", "locationcode": "code",
		"name": "name", "nombre": "name", "ubicacion": "name",
		"locationtype": "location_type", "tipo": "location_type", "tipoubicacion": "location_type",
		"locationrole": "location_role", "rol": "location_role",
		"parentcode": "parent_code", "codigopadre": "parent_code", "padre": "parent_code",
		"qrtoken": "qr_token", "qr": "qr_token",
		"rfidepc": "rfid_epc", "epc": "rfid_epc",
		"mapx": "map_x", "x": "map_x",
		"mapy": "map_y", "y": "map_y",
		"status": "status", "estado": "status",
	},
	EntitySuppliers: {
		"name": "name", "nombre": "name", "proveedor": "name", "razonsocial": "name", "supplier": "name",
		"phonecode": "phone_code", "prefijo": "phone_code", "codigopais": "phone_code",
		"phone": "phone", "telefono": "phone", "whatsapp": "phone", "movil": "phone",
		"email": "email", "correo": "email", "correoelectronico": "email",
		"avgleaddays": "avg_lead_time_days", "avgleadtimedays": "avg_lead_time_days", "leadtime": "avg_lead_time_days", "diasentrega": "avg_lead_time_days",
		"notes": "notes", "notas": "notes", "observaciones": "notes",
		"status": "status", "estado": "status",
	},
	EntityItems: {
		"sku": "sku", "codigo": "sku", "codigointerno": "sku", "referencia": "sku", "ref": "sku",
		"barcode": "barcode", "codigobarras": "barcode", "codigodebarras": "barcode", "ean": "barcode", "ean13": "barcode", "upc": "barcode",
		"qrtoken": "qr_token", "qr": "qr_token",
		"name": "name", "nombre": "name", "articulo": "name", "producto": "name", "descripcion": "name",
		"itemkind": "item_kind", "tipo": "item_kind", "naturaleza": "item_kind",
		"category": "category", "categoria": "category", "familia": "category",
		"baseunit": "base_unit", "unidad": "base_unit", "unidadbase": "base_unit", "uom": "base_unit",
		"packsizenote": "pack_size_note", "formato": "pack_size_note", "presentacion": "pack_size_note",
		"minstock": "min_stock", "stockminimo": "min_stock", "minimo": "min_stock", "rop": "min_stock",
		"parlevel": "par_level", "nivelpar": "par_level", "stockmaximo": "par_level",
		"safetystockdays": "safety_stock_days", "diasseguridad": "safety_stock_days",
		"orderingcost": "ordering_cost", "costepedido": "ordering_cost",
		"holdingcostannual": "holding_cost_annual", "costealmacenaje": "holding_cost_annual",
		"lastunitcost": "last_unit_cost", "coste": "last_unit_cost", "costo": "last_unit_cost", "costounitario": "last_unit_cost", "costeunitario": "last_unit_cost", "preciocompra": "last_unit_cost",
		"lastsaleprice": "last_sale_price", "precio": "last_sale_price", "precioventa": "last_sale_price", "pvp": "last_sale_price",
		"currency": "currency", "moneda": "currency", "divisa": "currency",
		"preferredsuppliername": "preferred_supplier_name", "proveedor": "preferred_supplier_name", "proveedorpreferido": "preferred_supplier_name",
		"defaultlocationcode": "default_location_code", "ubicacion": "default_location_code", "ubicaciondefecto": "default_location_code",
		"assetstatus": "asset_status", "estadoactivo": "asset_status",
		"maintenancenotes": "maintenance_notes", "notasmantenimiento": "maintenance_notes",
		"nextmaintenancedate": "next_maintenance_date", "proximomantenimiento": "next_maintenance_date",
		"notes": "notes", "notas": "notes", "observaciones": "notes",
		"status": "status", "estado": "status",
	},
	EntityItemUOMs: {
		"itemsku": "item_sku", "sku": "item_sku", "skuarticulo": "item_sku",
		"itembarcode": "item_barcode", "barcodearticulo": "item_barcode",
		"uomcode": "uom_code", "codigouom": "uom_code", "codigopresentacion": "uom_code",
		"uomlabel": "uom_label", "nombreuom": "uom_label", "presentacion": "uom_label",
		"factortobase": "factor_to_base", "factor": "factor_to_base", "unidadesporcaja": "factor_to_base",
		"barcode": "barcode", "codigobarras": "barcode", "ean": "barcode",
		"usagerole": "usage_role", "uso": "usage_role", "rol": "usage_role",
	},
	EntityRFIDTags: {
		"epc": "epc", "codigoepc": "epc",
		"tid": "tid",
		"tagtype": "tag_type", "tipotag": "tag_type", "tecnologia": "tag_type",
		"targettype": "target_type", "objetivo": "target_type", "tipoobjetivo": "target_type",
		"itemsku": "item_sku", "sku": "item_sku",
		"uomcode": "uom_code", "codigouom": "uom_code",
		"locationcode": "location_code", "ubicacion": "location_code", "codigoubicacion": "location_code",
		"batchcode": "batch_code", "lote": "batch_code", "codigolote": "batch_code",
		"status": "status", "estado": "status",
	},
	EntityInitialStock: {
		"itemsku": "item_sku", "sku": "item_sku",
		"itembarcode": "item_barcode", "barcode": "item_barcode", "ean": "item_barcode", "codigobarras": "item_barcode",
		"locationcode": "location_code", "ubicacion": "location_code", "codigoubicacion": "location_code", "almacen": "location_code",
		"qty": "qty", "cantidad": "qty", "stock": "qty", "stockinicial": "qty", "existencia": "qty",
		"batchcode": "batch_code", "lote": "batch_code", "codigolote": "batch_code",
		"expiresat": "expires_at", "caducidad": "expires_at", "fechacaducidad": "expires_at", "vencimiento": "expires_at", "fechavencimiento": "expires_at",
		"unitcost": "unit_cost", "coste": "unit_cost", "costo": "unit_cost", "costounitario": "unit_cost",
		"currency": "currency", "moneda": "currency", "divisa": "currency",
		"notes": "notes", "notas": "notes", "observaciones": "notes",
	},
}

// SuggestMapping maps detected spreadsheet headers to canonical fields using normalized ES/EN synonyms.
// Unknown columns are deliberately left unmapped (custom_attributes is strictly opt-in).
func SuggestMapping(entity EntityKind, headers []string) map[string]string {
	syns := entitySynonyms[entity]
	if syns == nil {
		return map[string]string{}
	}
	out := make(map[string]string)
	usedTargets := make(map[string]bool)
	for _, h := range headers {
		trimmed := strings.TrimSpace(h)
		if trimmed == "" {
			continue
		}
		norm := NormalizeHeader(trimmed)
		if target, ok := syns[norm]; ok && !usedTargets[target] {
			out[trimmed] = target
			usedTargets[target] = true
		}
	}
	return out
}
