package excel

import (
	"fmt"
	"strings"

	"github.com/odiseo0/magatzem-api/internal/exports/domain"
	"github.com/xuri/excelize/v2"
)

type templateColumn struct {
	Header      string
	Required    bool
	IsCodeText  bool
	Width       float64
	EnumValues  []string
	Example     string
	Description string
}

var templateSpecs = map[domain.TemplateEntity][]templateColumn{
	domain.TemplateLocations: {
		{Header: "code", Required: true, IsCodeText: true, Width: 18, Example: "ALM-01-Z1", Description: "Código único de ubicación dentro del workspace (Texto)."},
		{Header: "name", Required: true, Width: 26, Example: "Estantería A1", Description: "Nombre legible de la ubicación."},
		{Header: "location_type", Required: true, Width: 16, EnumValues: []string{"warehouse", "zone", "aisle", "rack", "bin"}, Example: "rack", Description: "Tipo estructural: warehouse, zone, aisle, rack, bin."},
		{Header: "location_role", Required: false, Width: 16, EnumValues: []string{"pick_face", "reserve", "dock", "quarantine", "transit"}, Example: "reserve", Description: "Rol operativo (por defecto reserve)."},
		{Header: "parent_code", Required: false, IsCodeText: true, Width: 18, Example: "ALM-01", Description: "Código de ubicación padre (debe existir en DB o en el mismo archivo)."},
		{Header: "qr_token", Required: false, IsCodeText: true, Width: 24, Example: "LOC-QR-001", Description: "Token QR único (autogenerado si se omite)."},
		{Header: "rfid_epc", Required: false, IsCodeText: true, Width: 26, Example: "E280117000000201", Description: "EPC RFID asociado a la ubicación (opcional)."},
		{Header: "map_x", Required: false, Width: 12, Example: "10.50", Description: "Coordenada X en mapa visual (opcional)."},
		{Header: "map_y", Required: false, Width: 12, Example: "4.25", Description: "Coordenada Y en mapa visual (opcional)."},
		{Header: "status", Required: false, Width: 14, EnumValues: []string{"active", "inactive"}, Example: "active", Description: "Estado: active o inactive."},
	},
	domain.TemplateSuppliers: {
		{Header: "name", Required: true, Width: 28, Example: "Distribuidora Médica Sur", Description: "Nombre único del proveedor (normalizado sin distinguir mayúsculas)."},
		{Header: "phone_code", Required: false, IsCodeText: true, Width: 14, Example: "+34", Description: "Prefijo telefónico internacional (Texto)."},
		{Header: "phone", Required: false, IsCodeText: true, Width: 18, Example: "600112233", Description: "Número de teléfono o WhatsApp (Texto)."},
		{Header: "email", Required: false, Width: 26, Example: "pedidos@medicasur.es", Description: "Correo de contacto (opcional)."},
		{Header: "avg_lead_time_days", Required: false, Width: 18, Example: "5", Description: "Días promedio de reposición (entero >= 0)."},
		{Header: "notes", Required: false, Width: 32, Example: "Entrega martes y jueves", Description: "Notas comerciales u operativas."},
		{Header: "status", Required: false, Width: 14, EnumValues: []string{"active", "inactive"}, Example: "active", Description: "Estado: active o inactive."},
	},
	domain.TemplateItems: {
		{Header: "sku", Required: false, IsCodeText: true, Width: 18, Example: "00458-GNT", Description: "Código SKU interno (Texto; preserva ceros iniciales)."},
		{Header: "barcode", Required: false, IsCodeText: true, Width: 20, Example: "7591234567890", Description: "Código de barras EAN/UPC (Texto; evita notación científica)."},
		{Header: "qr_token", Required: false, IsCodeText: true, Width: 24, Example: "ITM-QR-00458", Description: "Token QR único (autogenerado si se omite)."},
		{Header: "name", Required: true, Width: 30, Example: "Guantes Nitrilo Talla M", Description: "Nombre del artículo."},
		{Header: "item_kind", Required: true, Width: 22, EnumValues: []string{"consumable", "expirable_consumable", "reusable_asset"}, Example: "expirable_consumable", Description: "Naturaleza: consumable, expirable_consumable, reusable_asset."},
		{Header: "category", Required: true, Width: 18, Example: "EPIs", Description: "Categoría del catálogo."},
		{Header: "base_unit", Required: true, Width: 14, EnumValues: []string{"unit", "box", "pack", "bottle", "roll", "set", "kit", "tray"}, Example: "box", Description: "Unidad base: unit, box, pack, bottle, roll, set, kit, tray."},
		{Header: "pack_size_note", Required: false, Width: 20, Example: "Caja x 100 uds", Description: "Nota informativa del formato de empaque."},
		{Header: "min_stock", Required: false, Width: 12, Example: "10", Description: "Stock mínimo / punto de reorden (entero >= 0)."},
		{Header: "par_level", Required: false, Width: 12, Example: "40", Description: "Nivel objetivo PAR (>= min_stock)."},
		{Header: "safety_stock_days", Required: false, Width: 18, Example: "7", Description: "Días de stock de seguridad (>= 0)."},
		{Header: "last_unit_cost", Required: false, Width: 16, Example: "8.50", Description: "Coste unitario de referencia (decimal exacto)."},
		{Header: "last_sale_price", Required: false, Width: 16, Example: "12.90", Description: "Precio de venta de referencia (decimal exacto)."},
		{Header: "currency", Required: false, Width: 12, EnumValues: []string{"USD", "EUR", "MXN", "COP", "ARS", "PEN", "CLP"}, Example: "EUR", Description: "Moneda ISO-4217 (obligatoria si hay costes/precios)."},
		{Header: "preferred_supplier_name", Required: false, Width: 24, Example: "Distribuidora Médica Sur", Description: "Nombre exacto del proveedor preferido (opcional)."},
		{Header: "default_location_code", Required: false, IsCodeText: true, Width: 20, Example: "ALM-01-Z1", Description: "Código de ubicación por defecto (opcional)."},
		{Header: "asset_status", Required: false, Width: 18, EnumValues: []string{"operational", "maintenance", "damaged", "retired", "in_sterilization"}, Example: "", Description: "Obligatorio solo para reusable_asset."},
		{Header: "next_maintenance_date", Required: false, Width: 20, Example: "", Description: "Fecha YYYY-MM-DD (solo reusable_asset)."},
		{Header: "notes", Required: false, Width: 28, Example: "Sin látex", Description: "Observaciones del artículo."},
		{Header: "status", Required: false, Width: 14, EnumValues: []string{"active", "inactive"}, Example: "active", Description: "Estado: active o inactive."},
	},
	domain.TemplateItemUOMs: {
		{Header: "item_sku", Required: false, IsCodeText: true, Width: 18, Example: "00458-GNT", Description: "SKU del artículo padre (obligatorio si no se indica item_barcode)."},
		{Header: "item_barcode", Required: false, IsCodeText: true, Width: 20, Example: "7591234567890", Description: "Código de barras del artículo padre (alternativo a item_sku)."},
		{Header: "uom_code", Required: true, IsCodeText: true, Width: 16, Example: "MASTER10", Description: "Código único de la presentación UOM (Texto)."},
		{Header: "uom_label", Required: true, Width: 22, Example: "Caja Máster x10", Description: "Nombre legible de la presentación."},
		{Header: "factor_to_base", Required: true, Width: 16, Example: "10", Description: "Factor entero (> 0) hacia la unidad base."},
		{Header: "barcode", Required: false, IsCodeText: true, Width: 20, Example: "17591234567897", Description: "Código de barras propio de este empaque (opcional)."},
		{Header: "usage_role", Required: true, Width: 16, EnumValues: []string{"purchase", "storage", "dispatch"}, Example: "purchase", Description: "Uso: purchase, storage o dispatch."},
	},
	domain.TemplateRFIDTags: {
		{Header: "epc", Required: true, IsCodeText: true, Width: 28, Example: "E28011700000020112345678", Description: "Identificador EPC hexadecimal único (Texto)."},
		{Header: "tid", Required: false, IsCodeText: true, Width: 26, Example: "E200341201234567", Description: "TID único de silicio (opcional, Texto)."},
		{Header: "tag_type", Required: true, Width: 12, EnumValues: []string{"uhf", "nfc"}, Example: "uhf", Description: "Tecnología: uhf o nfc."},
		{Header: "target_type", Required: true, Width: 18, EnumValues: []string{"item_unit", "item_uom_pack", "batch", "reusable_asset", "location"}, Example: "item_unit", Description: "Entidad objetivo: item_unit, item_uom_pack, batch, reusable_asset, location."},
		{Header: "item_sku", Required: false, IsCodeText: true, Width: 18, Example: "00458-GNT", Description: "SKU del artículo (obligatorio salvo target_type = location)."},
		{Header: "uom_code", Required: false, IsCodeText: true, Width: 16, Example: "", Description: "Código UOM (obligatorio si target_type = item_uom_pack)."},
		{Header: "location_code", Required: false, IsCodeText: true, Width: 18, Example: "ALM-01-Z1", Description: "Código de ubicación (obligatorio si target_type = location o batch)."},
		{Header: "batch_code", Required: false, IsCodeText: true, Width: 18, Example: "", Description: "Código de lote (obligatorio si target_type = batch)."},
		{Header: "status", Required: false, Width: 14, EnumValues: []string{"active", "dispatched", "detached", "damaged", "lost"}, Example: "active", Description: "Estado del tag (por defecto active)."},
	},
	domain.TemplateInitialStock: {
		{Header: "item_sku", Required: false, IsCodeText: true, Width: 18, Example: "00458-GNT", Description: "SKU del artículo existente (obligatorio si no se indica item_barcode)."},
		{Header: "item_barcode", Required: false, IsCodeText: true, Width: 20, Example: "7591234567890", Description: "Código de barras del artículo existente (alternativo a item_sku)."},
		{Header: "location_code", Required: true, IsCodeText: true, Width: 18, Example: "ALM-01-Z1", Description: "Código de ubicación destino existente."},
		{Header: "qty", Required: true, Width: 12, Example: "50", Description: "Cantidad inicial entera (> 0). Máximo 2,000 filas por lote."},
		{Header: "batch_code", Required: false, IsCodeText: true, Width: 18, Example: "LOTE-2027-01", Description: "Código de lote (OBLIGATORIO si item_kind = expirable_consumable)."},
		{Header: "expires_at", Required: false, Width: 16, Example: "2027-12-31", Description: "Fecha de vencimiento YYYY-MM-DD (OBLIGATORIO y >= hoy si es caducable)."},
		{Header: "unit_cost", Required: false, Width: 14, Example: "8.50", Description: "Coste unitario de entrada (decimal exacto)."},
		{Header: "currency", Required: false, Width: 12, EnumValues: []string{"USD", "EUR", "MXN", "COP", "ARS", "PEN", "CLP"}, Example: "EUR", Description: "Moneda ISO-4217 (obligatoria si se indica unit_cost)."},
		{Header: "notes", Required: false, Width: 28, Example: "Stock inicial apertura", Description: "Observación opcional (auditada en Kardex)."},
	},
}

// GenerateImportTemplate builds a smart .xlsx import template for entity with:
// - explicit Text (@) formatting on identifier columns to protect EAN-13/SKU leading zeros
// - Excel Data Validation dropdown lists on enum columns
// - frozen header row and a companion instructions sheet.
// Source: https://pkg.go.dev/github.com/xuri/excelize/v2#File.AddDataValidation
func GenerateImportTemplate(entity domain.TemplateEntity) ([]byte, error) {
	cols, ok := templateSpecs[entity]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported template entity %q", domain.ErrValidation, entity)
	}

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	const dataSheet = "data"
	const guideSheet = "instructions"
	if err := f.SetSheetName("Sheet1", dataSheet); err != nil {
		return nil, fmt.Errorf("rename template sheet: %w", err)
	}
	if _, err := f.NewSheet(guideSheet); err != nil {
		return nil, fmt.Errorf("create instructions sheet: %w", err)
	}

	headerStyleID, err := f.NewStyle(&excelize.Style{
		Font:      &excelize.Font{Bold: true, Color: "#0F172A"},
		Fill:      excelize.Fill{Type: "pattern", Color: []string{"#E2E8F0"}, Pattern: 1},
		Alignment: &excelize.Alignment{Vertical: "center"},
	})
	if err != nil {
		return nil, fmt.Errorf("create header style: %w", err)
	}
	textStyleID, err := f.NewStyle(&excelize.Style{
		NumFmt: 49, // "@" Text format
	})
	if err != nil {
		return nil, fmt.Errorf("create text style: %w", err)
	}

	for idx, col := range cols {
		colLetter, err := excelize.ColumnNumberToName(idx + 1)
		if err != nil {
			return nil, fmt.Errorf("column name %d: %w", idx+1, err)
		}
		width := col.Width
		if width <= 0 {
			width = 18
		}
		if err := f.SetColWidth(dataSheet, colLetter, colLetter, width); err != nil {
			return nil, fmt.Errorf("set col width %s: %w", colLetter, err)
		}
		if col.IsCodeText {
			if err := f.SetColStyle(dataSheet, colLetter, textStyleID); err != nil {
				return nil, fmt.Errorf("set text col style %s: %w", colLetter, err)
			}
		}

		hdrAxis := colLetter + "1"
		if err := f.SetCellValue(dataSheet, hdrAxis, col.Header); err != nil {
			return nil, fmt.Errorf("set header %s: %w", hdrAxis, err)
		}
		if err := f.SetCellStyle(dataSheet, hdrAxis, hdrAxis, headerStyleID); err != nil {
			return nil, fmt.Errorf("set header style %s: %w", hdrAxis, err)
		}

		exAxis := colLetter + "2"
		if col.IsCodeText {
			if err := f.SetCellStyle(dataSheet, exAxis, exAxis, textStyleID); err != nil {
				return nil, fmt.Errorf("set example text style %s: %w", exAxis, err)
			}
		}
		if err := f.SetCellStr(dataSheet, exAxis, domain.SanitizeSpreadsheetCell(col.Example)); err != nil {
			return nil, fmt.Errorf("set example %s: %w", exAxis, err)
		}

		if len(col.EnumValues) > 0 {
			dv := excelize.NewDataValidation(true)
			dv.Sqref = fmt.Sprintf("%s2:%s5000", colLetter, colLetter)
			if err := dv.SetDropList(col.EnumValues); err != nil {
				return nil, fmt.Errorf("set droplist for %s: %w", col.Header, err)
			}
			if err := f.AddDataValidation(dataSheet, dv); err != nil {
				return nil, fmt.Errorf("add data validation for %s: %w", col.Header, err)
			}
		}
	}

	if err := f.SetPanes(dataSheet, &excelize.Panes{
		Freeze:      true,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	}); err != nil {
		return nil, fmt.Errorf("freeze panes on template: %w", err)
	}

	// Populate companion instructions sheet.
	guideHeaders := []string{"column", "required", "format", "allowed_values", "description"}
	for i, h := range guideHeaders {
		colLetter, _ := excelize.ColumnNumberToName(i + 1)
		_ = f.SetCellValue(guideSheet, colLetter+"1", h)
		_ = f.SetCellStyle(guideSheet, colLetter+"1", colLetter+"1", headerStyleID)
	}
	_ = f.SetColWidth(guideSheet, "A", "A", 24)
	_ = f.SetColWidth(guideSheet, "B", "B", 12)
	_ = f.SetColWidth(guideSheet, "C", "C", 14)
	_ = f.SetColWidth(guideSheet, "D", "D", 38)
	_ = f.SetColWidth(guideSheet, "E", "E", 56)

	for rIdx, col := range cols {
		rowNum := rIdx + 2
		reqStr := "optional"
		if col.Required {
			reqStr = "required"
		}
		fmtStr := "text/number"
		if col.IsCodeText {
			fmtStr = "Text (@)"
		}
		_ = f.SetCellStr(guideSheet, fmt.Sprintf("A%d", rowNum), col.Header)
		_ = f.SetCellStr(guideSheet, fmt.Sprintf("B%d", rowNum), reqStr)
		_ = f.SetCellStr(guideSheet, fmt.Sprintf("C%d", rowNum), fmtStr)
		_ = f.SetCellStr(guideSheet, fmt.Sprintf("D%d", rowNum), strings.Join(col.EnumValues, ", "))
		_ = f.SetCellStr(guideSheet, fmt.Sprintf("E%d", rowNum), col.Description)
	}
	_ = f.SetPanes(guideSheet, &excelize.Panes{
		Freeze:      true,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	})

	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("serialize template workbook: %w", err)
	}
	return buf.Bytes(), nil
}
