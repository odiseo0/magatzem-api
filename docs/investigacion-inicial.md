# Investigación Inicial y Fuente de Verdad: Gestión de Inventarios y Almacenes (magatzem)

**Fecha:** 2026-12-17  
**Estado:** Base consolidada v1  
**Propósito:** Servir como fuente de verdad funcional y referencia directa para el diseño del modelo de dominio, esquemas de base de datos, contratos de sincronización/API y experiencia de usuario del proyecto `magatzem`.

---

## 1. Visión de Producto y Propósito (`magatzem`)

El objetivo central de `magatzem` es resolver la problemática estructural de la gestión de inventarios y almacenes en pequeñas y medianas empresas (PyMEs) de manera **amena, sencilla, sin complicaciones en la implementación y sin fricción en el cambio de hábitos de los almacenistas**.

> **Principio rector:** *La complejidad logística vive en el motor del sistema, nunca en la pantalla del almacenista.*

Para lograrlo, este documento fusiona tres líneas de evidencia:
1. **Investigación de dominio logístico y operativo** (base NotebookLM y sus 20 fuentes).
2. **Análisis de mercado y UX ligera** (aplicaciones móviles/visuales tipo Sortly, BoxHero, CyberStockroom, Stowley, Scanlily, Orca Scan, StockFlow, Unleashed y Cleverence, además de causas de retorno a Excel).
3. **Patrones de producto y arquitectura validados en Nightingale** (`practice-inventory.md`, decisión `D44`, esquema físico §26 e implementación en escritorio/API), generalizados de consultorio a almacén PyME.

---

## 2. Resumen Ejecutivo y Evidencia Cuantitativa (Base NotebookLM)

La gestión de inventarios y almacenes representa una paradoja estructural en el entorno operativo de las PyMEs: las existencias constituyen habitualmente su **mayor activo financiero en el balance**, pero, simultáneamente, se consolidan como el **recurso operativo peor administrado**. Esta contradicción desencadena un impacto financiero y operativo directo que compromete la rentabilidad, la liquidez y la capacidad de crecimiento del negocio.

### Evidencia cuantitativa de la problemática internacional

* **Capital inmovilizado (LATAM retail / PyMEs):** Entre el **25% y el 35%** del capital de trabajo se encuentra atrapado en stock improductivo o de baja rotación.
* **Pérdidas estructurales y mermas (LATAM):** Entre el **5% y el 10%** del inventario total se pierde anualmente debido a caducidad, deterioro físico, mermas administrativas o robos.
* **Fallas en el cumplimiento de entregas (España):** El **39%** de los envíos sufre retrasos respecto a los plazos pactados (*On-Time In-Full* o OTIF comprometido), impactando directamente la fidelidad del cliente.
* **Crisis de talento y mano de obra:** El **84%** de las empresas del sector logístico reporta severas dificultades para contratar y retener personal cualificado en almacén, mientras que únicamente un **5%** afirma no sufrir escasez de mano de obra.

### Conclusión estratégica

La resolución de estas ineficiencias **no exige** la implantación inmediata de software hipercomplejo ni la ejecución de costosos e invasivos proyectos ERP desde el día uno. La optimización sostenible radica en la convergencia entre:
1. **Disciplina operativa rigurosa** respaldada por metodologías analíticas (clasificación ABC, punto de reorden / stock objetivo, cantidad económica de pedido, rotación FIFO/FEFO y auditorías cíclicas).
2. **Arquitectura de digitalización ligera, visual y móvil** (sistemas SGA/WMS ligeros o aplicaciones móviles con captura fotográfica, escaneo QR/barras y preparación para integración **RFID**).

---

## 3. Diagnóstico Operativo: Problemáticas Frecuentes y Ciclo de Abandono

Los fallos en la cadena de suministro interna responden a patrones recurrentes que erosionan la productividad y elevan el coste por pedido preparado.

### 3.1 Inexactitud de Datos e «Inventario Fantasma»

* **Causas:** Discrepancia sistemática entre las existencias físicas en estantería y los registros lógicos del sistema, impulsada por anotación manual en papel, actualización extemporánea de hojas de cálculo, movimientos internos no auditados, devoluciones no procesadas e interrupciones en el flujo de entrada al no practicar la **recepción a ciegas (*blind receiving*)**.
* **Consecuencias:** Compra redundante de mercancía existente, falsas roturas de stock (artículos presentes físicamente cuyo paradero se desconoce) y distorsión de decisiones comerciales por datos obsoletos.
* **Contramedida clave:** La recepción a ciegas mediante dispositivos móviles corta este error desde el muelle de carga al exigir al operario la validación física contra código de barras sin mostrarle previamente las cantidades esperadas.

### 3.2 Ineficiencias de Espacio, *Slotting* y Recorridos Excesivos

* **Gestión del espacio y *slotting*:** La ausencia de una estrategia dinámica de ubicación (*slotting*), las posiciones fijas mal dimensionadas y la expansión incontrolada del catálogo (*SKU proliferation*) proyectan una falsa saturación de capacidad, induciendo inversiones innecesarias en alquiler o construcción de metros cuadrados adicionales.
* **Impacto en la dinámica de *picking*:** *Layouts* desorganizados y falta de segregación entre áreas de preparación (*pick faces*) y zonas de almacenamiento de reserva obligan a desplazamientos improductivos. Los recorridos excesivos representan **hasta el 50% del tiempo total de *picking***, elevando sustancialmente el coste laboral por pedido preparado.

### 3.3 Vulnerabilidad Manual, «Click Penalty» y Retorno a Excel (*Excel Fallback*)

* **Riesgos operativos:** La gestión basada en la memoria tácita del personal, vales de papel o múltiples versiones desincronizadas de hojas de cálculo crea una arquitectura extremadamente frágil y dependiente de personas clave.
* **Desincronización arquitectónica:** Alta tasa de errores de digitación, ausencia de validación en tiempo real y falta de integraciones continuas (Webhooks o APIs REST) entre ventas, compras y operación de piso, impidiendo la visibilidad omnicanal.
* **Por qué fracasan los WMS/ERP tradicionales y el equipo vuelve a Excel:**
  * *Click penalty:* En Excel un cambio toma segundos; muchos WMS exigen 4–6 pantallas, listas desplegables y validaciones estrictas para un ajuste simple.
  * *Rigidez ante excepciones:* Cuando llega una caja sin código de barras, un bulto parcialmente dañado o un cambio urgente, el WMS rígido bloquea el flujo. Para no detener las entregas, el personal crea un **sistema paralelo en Excel, papel o WhatsApp** que en pocas semanas reemplaza al software como fuente real de verdad.
  * *Datos sucios iniciales:* Migrar catálogos con SKUs duplicados o unidades inconsistentes a un software inflexible provoca errores continuos percibidos como «el sistema no funciona».

### 3.4 Las Tres Causas de Abandono Validadas en Nightingale

La investigación de Nightingale resume el abandono temprano del software operativo en tres fallos concretos de diseño:
1. **Impuesto administrativo entre tareas:** exigir formularios largos para registrar consumos o movimientos cotidianos choca con la velocidad real del piso.
2. **Pérdida de confianza (*Garbage In, Garbage Out*):** en cuanto las prisas hacen que se salten registros, el saldo digital deja de reflejar el estante y el equipo deja de consultar el sistema.
3. **Tratar todo con la misma ficha:** obligar a capturar lote, vencimiento y empaque en artículos que no caducan (herramientas, ferretería estándar o activos reutilizables) genera fricción gratuita.

### 3.5 Merma, Desperdicio y Productos Problema por Sector

La pérdida silenciosa de margen proviene de caducidad de lotes, daños por manipulación inadecuada o robos internos (*shrinkage*). Valores de referencia como **% sobre la facturación total**:

| Sector | Merma típica (% facturación) | Causa principal |
| :--- | :--- | :--- |
| **Ferreterías y Materiales de Construcción** | **1% a 2%** | Extravío de piezas pequeñas y manipulación. |
| **Abarrotes y Comercio Minorista de Alimentación** | **2% a 4%** | Rotación inadecuada y manipulación a granel. |
| **Alimentos Frescos y Panaderías** | **3% a 6%** | Alta perecederidad y ciclo de vida ultracorto. |
| **Farmacias y Droguerías** | **Hasta un 7%** | Vencimiento estricto de fechas de caducidad y normativa sanitaria. |

---

## 4. Metodologías Fundamentales de Control de Stock (Motor Analítico)

La estabilidad del almacén requiere instrumentar reglas estandarizadas de priorización, reabastecimiento, rotación y auditoría, ejecutadas de forma transparente por el sistema.

### 4.1 Clasificación ABC (Principio de Pareto 80/15/5)

Asigna la intensidad de control operativo según el valor del consumo anual o ingresos generados por cada SKU:

* **Categoría A:** **20%** de los productos que generan el **80%** de los ingresos. Exigen monitoreo diario, inventario de seguridad robusto, conteos cíclicos mensuales o continuos y acuerdos de nivel de servicio estrictos con proveedores.
* **Categoría B:** **30%** de los productos que generan el **15%** de los ingresos. Requieren revisión semanal, reposición estandarizada y conteos cíclicos trimestrales.
* **Categoría C:** **50%** de los productos que aportan el **5%** de los ingresos. Consumen espacio y capital. Requieren revisión mensual o semestral, stock de seguridad mínimo y evaluación sistemática para descatalogación si acumulan **90 días sin rotación**.

**Pasos de ejecución de la clasificación ABC:**
1. Exportar (o consultar del Kardex) el historial consolidado de ventas/consumo por SKU de los últimos **3 a 6 meses**.
2. Calcular el valor total acumulado por referencia (`Cantidad vendida × Precio unitario o Coste`).
3. Ordenar el catálogo de mayor a menor según el valor financiero generado.
4. Calcular el porcentaje individual y el porcentaje acumulado sobre el total general.
5. Asignar **Categoría A** hasta el **80%** acumulado, **Categoría B** del **80.01% al 95%**, y **Categoría C** del **95.01% al 100%**.

### 4.2 Reposición en Dos Capas: Pragmática (`min_stock` + `par_level`) y Analítica (`ROP` + `EOQ`)

Para no bloquear la adopción el día uno ni renunciar al rigor matemático cuando hay historial, `magatzem` combina dos capas complementarias:

#### Capa 1 · Operación inmediata (`min_stock` + `par_level`, heredado de Nightingale / ZenSupplies)
* Cada artículo puede definir un **umbral mínimo (`min_stock`)** y un **stock objetivo (`par_level`)**, con invariante `par_level >= min_stock`.
* El sistema deriva automáticamente el semáforo (`out_of_stock` si `0`, `low_stock` si `<= min_stock`, `ok` si `> min_stock`) y calcula la cantidad sugerida a pedir:
  $$\text{Cantidad Sugerida} = \max(\text{par\_level} - \text{current\_qty},\; 0)$$

#### Capa 2 · Cálculo analítico automatizable (`ROP` y `EOQ`, base NotebookLM)
A medida que el Kardex acumula histórico de consumo y compras, el motor puede sugerir o recalcular `min_stock` y `par_level`:

* **Punto de Reorden (Reorder Point - ROP) y Stock de Seguridad:**

$$\text{Punto de Reorden (ROP)} = (\text{Consumo Diario Promedio} \times \text{Tiempo de Entrega en Días}) + \text{Stock de Seguridad}$$

*Ejemplo práctico:* Consumo de `5` unidades diarias, *lead time* del proveedor de `7` días y colchón de seguridad de `3` días (`5 × 3 = 15` unidades):

$$\text{ROP} = (5 \times 7) + 15 = 35 + 15 = 50\text{ unidades}$$

Al caer la posición física más órdenes en tránsito a 50 unidades, se dispara la sugerencia/solicitud de pedido. El **Stock de Seguridad** amortigua volatilidades de demanda o retrasos del proveedor.

* **Cantidad Económica de Pedido (Economic Order Quantity - EOQ):**
Determina el tamaño de lote de compra ($Q$) que minimiza la suma de costes anuales de emisión de pedidos y costes de mantenimiento de inventario:

$$\text{EOQ} = \sqrt{\frac{2 \cdot D \cdot S}{H}}$$

Donde:
* $D$ = Demanda anual de la referencia (unidades).
* $S$ = Coste fijo por emitir un pedido (gestión administrativa, transporte, recepción).
* $H$ = Coste anual de mantener una unidad en inventario (almacenamiento, capital, seguro).

### 4.3 Reglas de Rotación (FIFO y FEFO) y Gestión de Cuarentena

* **FIFO (*First In, First Out*):** Las unidades con mayor antigüedad en almacén salen primero; previene obsolescencia y deterioro de empaques.
* **FEFO (*First Expired, First Out*):** Prioriza la salida según la fecha de vencimiento más próxima, independientemente de la fecha de ingreso. Exigencia sanitaria/legal en sectores farmacéutico, alimentario y químico.
* **Reglas operativas concretas heredadas de Nightingale (`D44` / `IN-O04`, `IN-O05`):**
  * **FEFO automático en salida rápida:** Si en un descuento cotidiano (`-1` o salida rápida) de un artículo caducable no se indica lote manual, el sistema descuenta en orden `expires_at ASC, id ASC` únicamente de lotes con `status = 'active'`, `qty_remaining > 0` y `expires_at >= fecha_civil_local` (excluyendo vencidos y cuarentena).
  * **Ventanas deterministas de vencimiento:** Calculadas en lectura respecto a la fecha civil local de la cuenta:
    * `expired`: `< 0` días
    * `expiring_30d`: `0..30` días
    * `expiring_60d`: `31..60` días
    * `expiring_90d`: `61..90` días
    * `valid`: `> 90` días
  * **Cuarentena explícita:** Estado `quarantined` con motivo obligatorio/trazable (`quarantine_reason`) para aislar lotes vencidos, dañados o bajo inspección sin borrar saldo físico hasta su disposición.

### 4.4 Conteos Cíclicos (*Cycle Counting*)

El inventario físico anual paraliza la operación, requiere horas extraordinarias y tolera la acumulación de errores durante 365 días. La **auditoría cíclica continuada** audita diariamente o semanalmente muestras representativas sin detener el almacén:

* **Frecuencia por clasificación ABC:**
  * **Categoría A:** Conteo mensual (o muestreo continuo diario).
  * **Categoría B:** Conteo trimestral.
  * **Categoría C:** Conteo semestral o anual.
* **Regla crítica de integridad en conteo cíclico (validada en Nightingale):**
  * Si en un artículo **caducable** el conteo físico detecta un **sobrante** (`delta > 0`), el conteo rápido **bloquea** el ajuste ciego y solicita usar el flujo de «Ingresar stock con lote y vencimiento» para evitar inventario huérfano sin fecha de caducidad.

---

## 5. Ecosistema Tecnológico y Análisis Competitivo

### 5.1 Diferenciación Estructural: ERP Generalista vs. SGA/WMS Especializado

Un **ERP** está optimizado para contabilidad, facturación y finanzas (viendo el stock como saldo estático por almacén). Un **SGA/WMS** gobierna la ejecución física minuto a minuto. La integración puede empezar de forma asíncrona (lotes CSV) y evolucionar a conexiones bidireccionales en tiempo real mediante **APIs REST y Webhooks**.

| Dimensión Operativa | ERP Generalista | SGA / WMS Especializado |
| :--- | :--- | :--- |
| **Enfoque de arquitectura** | Gestión administrativa, contable y financiera agregada. | Dirección operativa física y gestión táctica de tareas en tiempo real. |
| **Granularidad de stock** | Control por compañía, sede o almacén global. | Control micro-espacial por ubicación exacta (pasillo, estante, altura, bin, lote y serie). |
| **Instrucción al operario** | Generación de albaranes o listas de *picking* estáticas en papel. | Guía dinámica paso a paso en terminales móviles (PDAs/Smartphones) con confirmación por escaneo. |
| **Optimización de rutas** | Sin capacidad de ordenamiento espacial de recorridos. | Algoritmos de secuenciación de rutas mínimas, agrupamiento por oleadas (*wave picking*) y zonas. |
| **Lógica de reposición** | Reactiva; detecta el agotamiento tras la falla de *picking*. | Proactiva; calcula consumos en *pick face* y genera reposición desde reserva antes del quiebre. |
| **Trazabilidad de productividad** | Registro de tiempos globales de facturación o despacho. | Telemetría en tiempo real: líneas preparadas, tiempos de ciclo, errores y rendimiento individual. |

### 5.2 Radiografía de Referentes Ligeros, Móviles y Especializados

| Plataforma | Fortaleza principal / UX diferenciadora | Limitación o fricción principal |
| :--- | :--- | :--- |
| **Sortly** | Referente en UX visual: fotos, carpetas, códigos QR y aprendizaje en minutos. | **Efecto *tier squeeze*** (límites acoplados de ítems y usuarios; p. ej., 500 ítems en Advanced ~\$49/mes, órdenes de compra bloqueadas hasta Ultra ~\$149/mes). Carece de lógica de almacén (ABC, ROP, FEFO, recepción a ciegas, ventas/ERP). |
| **BoxHero** | Transición fluida desde Excel: entradas/salidas, atributos (talla/color/marca), impresión de etiquetas y conteos colaborativos por equipo. | Enfoque general/retail; poca profundidad espacial de almacén (rutas de *picking*, mapa físico, recepción a ciegas o FEFO estricto). |
| **CyberStockroom** | **Mapa visual interactivo** del almacén con transferencias táctiles *drag-and-drop* entre pasillos, estantes o vehículos. | Menor profundidad en reposición matemática (EOQ/ROP), KPIs financieros (GMROI) y alta velocidad en muelle. |
| **Stowley** | Árbol rígido de ubicaciones, fotos en entrada para evitar ambigüedad, distinción entre stock por cantidad e ítems individuales, portal de clientes. | Orientado a custodia/3PL y mudanzas más que a rotación comercial y analítica. |
| **Scanlily** | **Cero fricción de captura:** IA en foto/vídeo para catalogar y **códigos QR que funcionan como URLs** legibles con la cámara nativa sin instalar app. | Más cercano a inventario de activos/seguros/hogar que a control de alta rotación, lotes o KPIs logísticos. |
| **Orca Scan** | No-code altamente flexible en cualquier smartphone o lector Bluetooth, autocompletado desde bases globales y captura offline. | Al funcionar como hoja de cálculo con escáner, reglas estrictas (recepción a ciegas contra OC, FEFO, alertas ROP) exigen integraciones externas. |
| **StockFlow** | Alertas automáticas al alcanzar el ROP y gestión ágil de órdenes de compra. | Menor especialización en operativa física espacial de piso. |
| **Unleashed** | Lotes, series, compras y manufactura ligera en la nube (con app móvil WMS). | Mayor dependencia de conectividad en la nube y mayor complejidad/coste de adopción. |
| **Cleverence** | **Motor offline-first real** con cola local de transacciones y recepción guiada/a ciegas en terminales industriales (Zebra, Honeywell). | Pensado como *middleware* sobre ERPs pesados (SAP, Dynamics), lejos del enfoque *plug-and-play* para una PyME. |
| **ZenSupplies (ZenOne)** *(Nightingale)* | Modelo **Threshold + Par Level** que calcula qué pedir y consolida reposición evitando compras impulsivas. | Acoplamiento rígido a distribuidores y catálogos de EE. UU. |
| **Sowingo** *(Nightingale)* | Control estricto de lotes y caducidades **FEFO** para consumibles sensibles y de alto valor. | Complejidad diseñada para centros quirúrgicos corporativos con cumplimiento pesado. |
| **Dentalink / Medilink / Nimbo X** *(Nightingale)* | Semáforo claro de existencias, trazabilidad **Kardex** y puente con costos en contexto LatAm. | Pantallas densas estilo ERP clásico con demasiados pasos cotidianos. |

### 5.3 El Vacío de Mercado Identificado

Al cruzar las fuentes emerge una brecha clara:
* Las **apps visuales (Sortly, Scanlily, CyberStockroom)** logran adopción inmediata porque son móviles y sencillas, pero funcionan como «armarios digitales» sin rigor logístico ni KPIs accionables.
* Los **ERP/WMS clásicos** incorporan las fórmulas, lotes y trazabilidad, pero imponen tanta fricción al operario que terminan sustituidos por hojas de Excel paralelas.

La oportunidad de `magatzem` es ocupar exactamente el punto medio: **un SGA ligero con UX de app visual**, combinando la fricción mínima de captura (foto/QR/escaneo) con la topología espacial, un Kardex inmutable y un motor analítico que trabaje en segundo plano.

### 5.4 Captura Multimodal e Integración RFID (UHF / NFC)

* **Complementariedad progresiva:** Las fotografías y los códigos QR/barras resuelven el Día 1 sin inversión en hardware especializado; la tecnología **RFID** se incorpora como un canal de captura de alto rendimiento —tanto nativo como mediante aplicaciones externas integradas con `magatzem`— para registrar entradas, salidas, traslados y conteos sin fricción manual.
* **Modalidades clave soportadas:**
  * **RFID UHF (EPC Gen2 / ISO 18000-6C):** lectura masiva sin línea de vista (*bulk reading*) orientada a entradas/salidas en muelle, arcos o portales de paso y conteos cíclicos ultrarrápidos por pasillo.
  * **RFID HF / NFC (ISO 14443 / 15693):** lectura directa con smartphones estándar sin hardware industrial adicional, especialmente útil para etiquetas de estantería/ubicación, activos reutilizables o artículos de alto valor.
* **Arquitectura abierta para aplicaciones integradas:** el núcleo de `magatzem` expone contratos de ingesta (API REST / Webhooks) desacoplados del fabricante del lector o de la app móvil/*middleware* RFID que realice el escaneo, de modo que aplicaciones terceras o compañeras puedan registrar entradas y salidas directamente contra el Kardex único.

---

## 6. Aprendizajes y Patrones Rescatados de Nightingale (Generalizados a Almacén)

El diseño del módulo `inventory` en Nightingale ofrece soluciones probadas y listas para generalizar al contexto de almacén en `magatzem`:

### 6.1 Los «4 Momentos Reales» de Uso Cotidiano
En lugar de diseñar pantallas alrededor de tablas de base de datos, la experiencia diaria se optimiza para cuatro interacciones cronometradas:
1. **Salida o apertura rápida (~5 segundos):** ajustar `-1` / `+1` en un toque (o escaneo continuo) sin formularios intermedios.
2. **Conteo rápido por ubicación (~5 minutos):** elegir una zona/pasillo/estante y recorrerla en una lista enfocada operable **100% por teclado (`Tab` / `Enter`)** o móvil, viendo el delta en vivo (`+2`, `-1`, `0`) antes de confirmar ajustes atómicos al Kardex.
3. **«¿Qué toca pedir hoy?» (~1 minuto):** lista automática de reposición de artículos bajo `min_stock`, agrupada por **proveedor habitual**.
4. **Recepción de pedido (~2 minutos):** confirmar la entrada de lo recibido (o validar a ciegas), capturando lote/vencimiento únicamente donde aplica y coste unitario opcional.

### 6.2 Taxonomía Adaptativa por Naturaleza Operativa (`item_kind`)
La ficha y el comportamiento del sistema cambian según la naturaleza del artículo, ocultando campos irrelevantes:
* `consumable` *(Mercancía / consumible estándar)*: se gasta/despacha y repone sin lotes ni caducidad.
* `expirable_consumable` *(Mercancía caducable / con lote)*: habilita lotes, rotación FEFO automática, alertas por bandas (`30/60/90` días) y cuarentena.
* `reusable_asset` *(Activos, herramientas y equipo reutilizable — generalización de `reusable_instrument`)*: no se consume en la venta, sino que circula, se presta, se mantiene o se da de baja (`operational | maintenance | damaged | retired`, con estados de dominio opcionales como `in_sterilization` cuando aplique), notas de mantenimiento y fecha próxima de revisión.

### 6.3 Reposición Pragmática para PyMEs y LATAM
* Agrupación automática de sugeridos por proveedor habitual.
* Generación de **texto limpio formateado para copiar y enviar por WhatsApp** + **vista imprimible / PDF**, respaldado por órdenes internas ligeras (`draft → sent → received | cancelled`), sin requerir integraciones EDI con proveedores.

### 6.4 Unidades Prácticas de Conteo y Plantillas Iniciales Idempotentes
* Unidad práctica de conteo (`counting_unit`: `unit`, `box`, `pack`, `bottle`, `roll`, `set`, `kit`, `tray`) más nota de equivalencia (`pack_size_note`), escalable en `magatzem` a conversiones Multi-UOM reales (p. ej. compra por caja máster, despacho por unidad).
* **Plantillas de arranque (`starter_templates`)** idempotentes (`template_item_code`) por rubro (ferretería, abarrotes, farmacia, repuestos, etc.) para eliminar la parálisis de la pantalla en blanco el día uno.

### 6.5 Permisos en 3 Niveles, Sincronización Silenciosa y Legibilidad Operativa
* **Tres permisos jerárquicos limpios:** `read` (ver tablero, Kardex, alertas y reposición), `use` (registrar salidas/entradas rápidas y conteos por ubicación) y `manage` (catálogo, umbrales, lotes/cuarentena, mermas, ubicaciones, proveedores y órdenes de compra), desacoplados de facturación u otros módulos.
* **Sincronización invisible en el flujo diario:** el operario nunca ve contadores técnicos ni banners molestos mientras trabaja offline; únicamente los conflictos reales (p. ej. stock insuficiente remoto al sincronizar) aparecen en una bandeja dedicada **«Por revisar»**.
* **Reglas estrictas de interfaz:** nunca comunicar estado solo por color (siempre acompañar con texto e ícono), y usar `tabular-nums` en todas las cifras y deltas.

---

## 7. Diseño para el Cambio de Hábitos e Implementación Progresiva

### 7.1 Principios de Diseño Centrados en el Almacenista
1. **Apoyarse en gestos ya existentes:** tomar foto del producto en recepción, usar `-1/+1` o escaneo continuo con cámara/lector Bluetooth, y enviar pedidos por WhatsApp, dejando la captura física lista para escalar hacia escaneo **RFID** vía lectores o aplicaciones integradas cuando el volumen operativo lo justifica.
2. **Micro-hábitos de 5 minutos:** sustituir inventarios generales traumáticos por misiones cortas por pasillo o estante.
3. **Resiliencia ante rotación de personal (84% de escasez de talento):** foto obligatoria/recomendada del artículo + ubicación legible por humanos (*Zona A → Pasillo 2 → Estante 3*) + códigos QR pegados en estantes (idealmente legibles incluso vía URL web sin instalar app, al estilo Scanlily).
4. **Excepciones sin bloqueos:** si llega mercancía rota, sin etiqueta o con diferencia, ofrecer un flujo de **«Incidencia / Cuarentena con foto» en 10 segundos** para registrar el hecho sin frenar el muelle ni empujar al equipo de regreso al papel.
5. **Offline-first real:** colas locales basadas en eventos/deltas para operar sin cortes en zonas sin cobertura Wi-Fi.

### 7.2 Hoja de Ruta Operativa en 5 Pasos (Base NotebookLM)

```text
[Paso 1: Unidad Mínima] ➔ [Paso 2: Foto y QR] ➔ [Paso 3: Jerarquía Física] ➔ [Paso 4: Piloto Top 100] ➔ [Paso 5: Ritmo Cíclico]
```

1. **Definir la Unidad Mínima de Control:** establecer la unidad indivisible de control/despacho (diferenciar caja máster de 50 unidades vs. ítem individual, y configurar equivalencias cuando aplique).
2. **Fotografiar y Etiquetar en Entrada:** capturar fotografía del artículo al ingreso y adherir etiqueta QR o código de barras en contenedor o producto.
3. **Estructurar la Jerarquía Física de Ubicaciones:** homologar codificación digital y señalética física siguiendo la convención:
   $$\text{Almacén} \rightarrow \text{Zona} \rightarrow \text{Pasillo} \rightarrow \text{Estante/Rack} \rightarrow \text{Nivel/Bin}$$
4. **Ejecutar Piloto con los Primeros 100 SKUs:** desplegar inicialmente con las 100 referencias de mayor rotación (Top Categoría A) para validar reglas de ubicación y *picking* antes de migrar todo el catálogo.
5. **Instituir el Ritmo de Auditoría Cíclica:** sostener la exactitud mediante conteos diarios o semanales breves por zona/pasillo, eliminando inventarios generales masivos.

### 7.3 Modelo de Adopción Progresiva en 3 Capas Temporales

| Etapa | Qué hace el equipo (hábito mínimo) | Qué resuelve inmediatamente |
| :--- | :--- | :--- |
| **Día 1 · Orden visible** | Importa desde Excel o elige una plantilla por rubro, o carga sus **Top 50–100 SKUs** con foto y ubicación. Registra entradas y salidas rápidas (`-1/+1`). | Visibilidad inmediata de *qué hay* y *dónde está* sin frenar ventas ni muelle. |
| **Semana 2 · Rutina ligera** | Fija `min_stock` y `par_level` en referencias clave, pega etiquetas QR (impresora térmica o papel adhesivo común) y hace conteos rápidos de 5 minutos por ubicación. | Fin de compras impulsivas y quiebres sorpresa; lista de pedido lista para WhatsApp en 1 clic. |
| **Mes 1+ · Piloto automático** | **No cambia su rutina diaria**, pero el Kardex ya acumuló historia. El sistema activa en segundo plano: **clasificación ABC**, agenda sugerida de conteos cíclicos, **recepción a ciegas** opcional, alertas de **lotes/FEFO**, los **4 KPIs del lunes** y activación opcional de **lectura RFID** (propia o desde aplicaciones integradas) para entradas/salidas y conteos masivos. | Control profesional (menor merma, menor stock muerto y mayor liquidez) sin entrenar al equipo en fórmulas complejas. |

---

## 8. Los 4 KPIs Esenciales de Control Semanal (Lunes a Primera Hora)

La dirección operativa del almacén se sintetiza en la revisión semanal de cuatro indicadores alimentados directamente por el Kardex y el coste unitario opcional:

### 1. Días de Inventario Disponible (*Days of Inventory on Hand* — DOH)
Mide la cobertura temporal del stock actual respecto a la velocidad media de salida/venta:

$$\text{Días de Stock} = \frac{\text{Valor del Inventario Promedio}}{\text{Coste de Ventas Diario}}$$

* **Metas sectoriales de referencia:**
  * Abarrotes / Supermercados: **20 a 35 días**.
  * Ferreterías: **45 a 75 días**.
  * Farmacias: **30 a 45 días**.

### 2. Porcentaje de SKUs Categoría A Agotados (`% Stockout A`)
Mide la proporción de referencias estrella en saldo cero o bajo punto de reorden.
* **Meta operativa:** mantener estrictamente **por debajo del 5%** para proteger ingresos y fidelidad del cliente.

### 3. Conteo de Stock Muerto (`> 90` días sin movimiento)
Evalúa número de referencias y capital inmovilizado en productos sin transacciones por más de tres meses.
* **Objetivo:** reducción continua mediante liquidaciones, devoluciones a proveedores, promociones cruzadas o descatalogación.

### 4. Margen Bruto Cruzado con Rotación (`GMROI` — *Gross Margin Return on Investment*)
Relaciona el rendimiento económico de la categoría con la velocidad de renovación física del inventario:

$$\text{GMROI} = \frac{\text{Margen Bruto Total}}{\text{Coste Promedio del Inventario}}$$

* **Objetivo:** evitar decisiones basadas solo en volumen de ventas, identificando productos de bajo margen que consumen espacio y capital de forma ineficiente.

---

## 9. Base de Referencia para Esquemas y Modelos de Base de Datos

Esta sección traduce el análisis previo en una guía directa para el futuro diseño de entidades, invariantes y contratos en `magatzem`.

### 9.1 Entidades Núcleo Candidatas

| Entidad | Propósito | Atributos clave | Origen |
| :--- | :--- | :--- | :--- |
| **`locations`** | Árbol jerárquico espacial del almacén y zonas de preparación/reserva. | `id`, `parent_id` (Almacén → Zona → Pasillo → Estante → Bin), `name`, `code`, `qr_code`, `rfid_epc` / etiqueta NFC opcional, `location_role` (`pick_face` \| `reserve` \| `dock` \| `quarantine` \| `transit`), `map_coords` opcional, `status`, `version`. | NotebookLM + CyberStockroom + Stowley + Nightingale |
| **`suppliers`** | Directorio de proveedores para reposición y cálculo de tiempos de entrega. | `id`, `name`, `phone_code`, `phone` (WhatsApp), `email`, `avg_lead_time_days` opcional, `notes`, `status`, `version`. | Nightingale + NotebookLM |
| **`items`** | Ficha maestra adaptativa del producto/activo. | `id`, `sku`, `barcode`, `qr_url_token`, `name`, `photo_ref`, `item_kind` (`consumable` \| `expirable_consumable` \| `reusable_asset`), `category`, `custom_attributes`, `counting_unit`, `pack_size_note`, `min_stock`, `par_level`, `abc_class` (derivada `A` \| `B` \| `C`), `preferred_supplier_id`, `asset_status` / `maintenance_notes` / `next_maintenance_date` (si `reusable_asset`), `last_unit_cost`, `cost_currency`, `template_item_code`, `status`, `version`. | Nightingale + BoxHero + Scanlily + NotebookLM |
| **`item_uoms`** | Conversiones explícitas de unidades de medida (Multi-UOM). | `id`, `item_id`, `uom_name` (`unit`, `box`, `pallet`, etc.), `factor_to_base` (entero `> 0`, ej. `1 caja = 50 uds`), `barcode` por presentación, `usage_role` (`purchase` \| `storage` \| `dispatch`). | NotebookLM (Paso 1) + análisis Multi-UOM |
| **`stock_balances`** | Saldo físico actual desglosado por artículo y ubicación exacta (permite multi-ubicación, *pick face* vs. reserva y transferencias). | `item_id`, `location_id`, `qty_on_hand` (`>= 0`), `updated_at` (derivado transaccionalmente junto al Kardex). | NotebookLM + CyberStockroom |
| **`batches`** | Lotes y caducidades (exclusivo para `expirable_consumable`). | `id`, `item_id`, `location_id`, `batch_code`, `expires_at`, `qty_remaining` (`>= 0`), `status` (`active` \| `quarantined` \| `depleted`), `quarantine_reason`, `version`. | Nightingale (`D44`) |
| **`rfid_tags`** | Registro de etiquetas RFID (UHF/NFC) asignadas a unidades físicas, empaques, lotes, activos o ubicaciones (relación **N:1** frente al SKU del catálogo). | `id`, `epc` (único por cuenta), `tid` opcional (ID de fábrica del chip), `tag_type` (`uhf` \| `nfc`), `target_type` (`item_unit` \| `item_uom_pack` \| `batch` \| `reusable_asset` \| `location`), `item_id` opcional, `item_uom_id` opcional, `batch_id` opcional, `location_id` opcional, `status` (`active` \| `dispatched` \| `detached` \| `damaged` \| `lost`), `assigned_at`, `last_seen_at`, `version`. | Extensibilidad RFID e integraciones externas + Cleverence (fuente #16) |
| **`inventory_movements`** | **Kardex inmutable *append-only*** (fuente histórica para ABC, ROP, stock muerto y auditoría). | `id`, `item_id`, `location_id`, `target_location_id` (traspasos), `batch_id` opcional, `rfid_tag_id` opcional, `restock_order_id` opcional, `movement_kind` (`purchase_in`, `usage_out`, `transfer`, `cycle_count_adjustment`, `waste_expired`, `waste_damaged`, `shrinkage`, `return_in`, `asset_status_change`), `capture_method` (`manual` \| `barcode` \| `qr` \| `rfid_uhf` \| `rfid_nfc` \| `external_api`), `qty_delta`, `qty_before`, `qty_after`, `unit_cost` opcional, `cost_currency` opcional, `reason`, `actor_user_id`, `operation_id`, `occurred_at`. | Nightingale (`D44`) + NotebookLM |
| **`external_scan_sessions`** | Sesiones o lotes de ingesta desde aplicaciones integradas o lectores RFID antes de asentar movimientos en el Kardex. | `id`, `source_app`, `reader_id`, `antenna_id` opcional, `capture_method`, `direction` (`in` \| `out` \| `transfer` \| `cycle_count`), `location_id`, `raw_tag_count`, `deduplicated_count`, `status` (`received` \| `processed` \| `partial_error`), `operation_id`, `captured_at`, `processed_at`. | Integración de apps externas RFID + arquitectura idempotente |
| **`restock_orders` y `restock_order_items`** | Pedidos de reposición por proveedor y **recepción a ciegas**. | Orden: `id`, `supplier_id`, `status` (`draft` \| `sent` \| `received` \| `cancelled`), `blind_receiving` (bool), `ordered_at`, `received_at`, `notes`, `version`. Líneas: `item_id`, `requested_qty`, `counted_qty` / `received_qty`, `discrepancy_qty`, `unit_cost`, `cost_currency`, `batch_code`, `expires_at`. | Nightingale + NotebookLM / Cleverence |
| **`cycle_counts` / `cycle_count_lines`** | Sesiones de conteo cíclico por ubicación o clase ABC. | `location_id`, `abc_scope` opcional, `status`, `system_qty_snapshot`, `counted_qty`, `delta`, `resolution` (`adjusted` \| `pending_batch_intake` \| `incident`). | Nightingale + NotebookLM |
| **`incidents`** | Registro rápido (<10 s) de excepciones en muelle o piso sin bloquear el flujo. | `id`, `item_id` opcional, `location_id` opcional, `restock_order_id` opcional, `batch_id` opcional, `incident_type` (`damaged` \| `missing_barcode` \| `unlisted_item` \| `quantity_mismatch` \| `expired` \| `unknown_rfid_tag`), `photo_ref`, `notes`, `status`, `actor_user_id`, `created_at`. | Análisis de excepciones (WMS fallback) |

### 9.2 Invariantes y Decisiones Técnicas Clave

1. **Identificadores y aislamiento multi-tenant:** `UUIDv7` ordenables por tiempo y aislamiento por `account_id` / `workspace_id` con claves foráneas compuestas para impedir referencias cruzadas entre cuentas.
2. **Kardex inmutable (*append-only*):** sin `UPDATE` ni `DELETE` sobre `inventory_movements`; todo cambio de saldo físico deja rastro con `qty_before`, `qty_after = qty_before + qty_delta`, actor, motivo y `operation_id`. Sin Kardex no pueden calcularse automáticamente ABC, consumo diario (ROP), stock muerto (>90d), DOH ni GMROI.
3. **Cantidades enteras sobre unidad mínima + Multi-UOM:** las cantidades base se almacenan como enteros no negativos (`>= 0`) sobre la unidad indivisible de control; los empaques mayores (`caja`, `pack`, `palé`) se convierten mediante factores enteros explícitos en `item_uoms`.
4. **Costes exactos y opcionales:** `Numeric(12, 2)` en pareja coherente `(amount, currency)`. Capturar el coste en recepción es opcional para no frenar al almacenista, pero alimenta DOH y GMROI cuando existe.
5. **Concurrencia segura:** bloqueo pesimista de fila (`SELECT ... FOR UPDATE`) en movimientos de stock y lotes dentro de una única transacción; control optimista por `version` (`expected_version`) en edición de metadatos.
6. **Offline-first basado en deltas idempotentes:** los movimientos móviles offline viajan como deltas con `operation_id` único (nunca como sobrescritura `nuevo_total = X`) para que dos operarios no se pisen entre sí al recuperar conexión. Cualquier consumo offline que causaría saldo negativo en servidor se rechaza explícitamente (`409 CONFLICT / INSUFFICIENT_STOCK`) y pasa a una bandeja **«Por revisar»** sin crear saldos negativos silenciosos.
7. **Seguridad y permisos desacoplados:** roles mínimos `read`, `use`, `manage` independientes de contabilidad o módulos externos.
8. **Captura multimodal, identidad de instancia RFID e ingesta externa:**
   * Separar la identidad de catálogo (`items.sku` / `barcode`) de la identidad de instancia física (`rfid_tags.epc` / `tid`) en relación **N:1**, permitiendo etiquetar unidades individuales, cajas máster (`item_uoms`), lotes (`batches`), activos reutilizables o ubicaciones con ciclo de vida y reasignación auditada.
   * **Deduplicación de ráfagas (*burst deduplication*):** un lector o portal UHF puede detectar el mismo `EPC` decenas de veces en pocos segundos; la capa de ingesta (`external_scan_sessions`) debe deduplicar por ventana temporal/sesión e idempotencia (`operation_id`) antes de emitir movimientos.
   * **Unificación en el Kardex:** toda entrada, salida, traslado o conteo originado desde una aplicación RFID externa debe pasar por los mismos casos de uso y validaciones del Kardex inmutable (FEFO, cuarentena, stock no negativo, registro de tags desconocidos como `unknown_rfid_tag` en incidencias sin bloquear el muelle) y operar con credenciales/alcances dedicados para integraciones.

### 9.3 Extensiones Clave de `magatzem` frente a Nightingale

Respecto al módulo de consultorio en Nightingale, un sistema general de almacenes añade seis capacidades estructurales:
1. **Jerarquía espacial multi-nivel y saldo por ubicación** (`Almacén → Zona → Pasillo → Estante → Bin`), segregación *pick face* vs. reserva y transferencias entre ubicaciones.
2. **Escaneo móvil continuo + recepción a ciegas (*blind receiving*)** contra órdenes de compra, soportando cámara de smartphone y lectores Bluetooth HID.
3. **Motor analítico ABC + ROP/EOQ** sobre el Kardex para automatizar la frecuencia de conteos cíclicos y sugerir ajustes a `min_stock` / `par_level`.
4. **Multi-UOM real** (recepción por caja máster o palé, almacenaje y despacho por unidad mínima).
5. **Tablero semanal de los 4 KPIs** (DOH, `% Stockout A < 5%`, Stock Muerto `> 90d` y GMROI).
6. **Captura RFID (UHF/NFC) e ingesta abierta para aplicaciones integradas** (entradas/salidas masivas, identificación de instancias físicas y conteos sin línea de vista).

---

## 10. Fuentes y Referencias

### 10.1 Fuentes del Cuaderno NotebookLM (20 fuentes base)

1. **20 Inventory Management Challenges and Solutions for 2022 and Beyond | NetSuite** — https://www.netsuite.com/portal/resource/articles/inventory-management/inventory-management-challenges.shtml
2. **20 common problems with inventory management | TechTarget** — https://www.techtarget.com/news/20-common-problems-with-inventory-management/850001/
3. **9 PROBLEMAS DE GESTIÓN DE ALMACÉN: CAUSAS, IMPACTO Y CÓMO RESOLVERLOS CON UN SGA** — https://www.datadec.es/blog/problemas-gestion-almacen-causas-impacto-sga
4. **BoxHero: The Simplest Inventory Management Software** — https://www.boxhero.io/
5. **CyberStockroom: Visual Inventory Map Software** — https://www.cyberstockroom.com/
6. **How to Set Up an Inventory Management System for a Small Business** — https://stowley.com/blog/how-to-set-up-inventory-management-system-small-business
7. **Informe de investigación: Aplicaciones similares a Sortly y UX simple** — *(Documento Markdown interno del cuaderno, sin URL externa)*
8. **Informe de investigación: Problemática de gestión de inventarios y almacenes** — *(Documento Markdown interno del cuaderno, sin URL externa)*
9. **Inventory Control for SMBs: Complete Guide with Real Examples** — https://murett.app/en/blog/control-inventario-pymes
10. **Inventory Management Methods: FIFO, ABC, EOQ and More** — https://dika.design/inventory-management-methods/
11. **Inventory Management Software for Small Business (StockFlow)** — *(Página principal sin URL exacta en el texto; se referencian https://www.stockflowsystems.com/pricing y https://www.stockflowsystems.com/free-inventory-management)*
12. **Los 20 retos más comunes en la gestión de existencias (y sus soluciones)** — https://caisoft.com/es/resources/20-most-common-inventory-management-challenges-the-solution/
13. **Mobile Warehouse Inventory Management for Small Businesses (Scanlily)** — https://www.scanlily.com/en/industries/warehouses
14. **Orca Scan: Barcode Tracking Software for Any Device** — https://orcascan.com/
15. **Sortly: Inventory Management Software, Simplified** — https://www.sortly.com/
16. **Top 10 SMB Inventory Systems with Mobile Barcode Scanning (Cleverence)** — https://www.cleverence.com/articles/wms-warehouse-apps/best-10-smb-inventory-systems-with-mobile-scanning-4827/
17. **Top 5 Sortly Alternatives for Small Businesses in 2026** — https://billbop.com/blog/sortly-alternatives
18. **Warehouse Management App for Small Business (Unleashed)** — https://www.unleashedsoftware.com/en-us/warehouse-management-app/
19. **Warehouse management: what it is, its 6 processes and how to tell if yours works | Ecommex Blog** — https://ecommex.com.mx/en/blog/warehouse-management-what-it-is
20. **Warehousing Tasks** — https://thesoftwaresociety.io/warehousing-tasks

### 10.2 Fuentes Internas del Ecosistema Nightingale

* **Especificación funcional y de investigación de inventario:** `nightingale-api/docs/practice-inventory.md`
* **Registro de decisiones arquitectónicas (`D44` · `IN-O01`–`IN-O08`):** `nightingale-api/docs/decisions.md`
* **Esquema físico PostgreSQL (§26):** `nightingale-api/docs/database-schema.md`
* **Componente de escritorio (`inventory`, límites, SQLite e intenciones offline):** `nightingale/docs/technical/components/inventory.md`
* **Lógica de conteo rápido por ubicación y validación FEFO en sobrantes:** `nightingale/src/features/inventory/cycle-count-helpers.ts`
* **Agrupación por proveedor, formato WhatsApp y recepción de órdenes:** `nightingale/src/features/inventory/restock-helpers.ts`

### 10.3 Referentes Adicionales y Análisis Complementario de Mercado

* **Referentes clínicos/comerciales documentados en Nightingale:**
  * **ZenSupplies (ZenOne):** modelo *Threshold + Par Level* para reposición sin compras impulsivas.
  * **Sowingo:** gestión estricta de lotes y caducidades FEFO en consumibles de alto valor.
  * **Dentalink / Medilink / Nimbo X:** semáforo de existencias y trazabilidad Kardex en contexto Latinoamérica.
* **Análisis complementario de mercado y adopción UX (consultas web 2026-12-17):**
  * **Limitaciones y estructura de precios de Sortly (*tier squeeze*):** Billbop (`billbop.com`), Vndly (`vndly.io`), Stackroom (`stackroom.io`), Bulbthings (`bulbthings.com`), Stockria (`stockria.com`), inFlow (`inflowinventory.com`), Inventoros (`inventoros.com`).
  * **Comparativa UX/funcional (BoxHero, CyberStockroom, Stowley, Scanlily):** sitios oficiales (`boxhero.io`, `cyberstockroom.com`, `stowley.com`, `scanlily.com`) y reseñas comparativas (`softwareadvice.com`, `technologycounter.com`, `getapp.com`).
  * **Capacidades móviles, recepción a ciegas y modo offline (Orca Scan, Unleashed, Cleverence):** documentación oficial de `orcascan.com`, `unleashedsoftware.com`, `theaccessgroup.com`, y artículos técnicos de `cleverence.com`.
  * **Causas de abandono de WMS y retorno a Excel (*Excel Fallback*):** análisis operativos de `glorytechsol.com`, `contivos.com`, `xorosoft.com`, `laceupsolutions.com`.
  * **Arquitectura RFID (EPC Gen2 UHF / NFC) e ingesta de aplicaciones externas:** alineación técnica para captura masiva sin línea de vista, identidad por instancia física y deduplicación en integraciones, extendiendo las capacidades móviles/RFID referenciadas en Cleverence (fuente #16) y el modelo de integración API/Webhooks de NotebookLM.
