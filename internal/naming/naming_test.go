package naming

import "testing"

// The cases are the electronic parts of the user's real board (sample.db).
func TestExtractRealBoard(t *testing.T) {
	cases := []struct {
		ref, val, fp, want string
	}{
		{"R15", "2.7kΩ", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", "R 2.7kΩ 0805"},
		{"R13", "5.1KΩ", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", "R 5.1kΩ 0805"},
		{"R5", "1k", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", "R 1kΩ 0805"},
		{"R7", "10kΩ", "R_0805_2012Metric", "R 10kΩ 0805"},
		{"R17", "0", "R_0402_1005Metric_Pad0.72x0.64mm_HandSolder", "R 0Ω 0402"},
		{"R8", "2mOhm", "R_2512_6332Metric_Pad1.52x3.35mm_HandSolder", "R 2mΩ 2512"},
		{"R16", "?Ω", "R_0805_2012Metric_Pad1.20x1.40mm_HandSolder", "R 0805"},
		{"C5", "100 nF", "C_0805_2012Metric_Pad1.18x1.45mm_HandSolder", "C 100nF 0805"},
		{"C3", "1µF", "C_0805_2012Metric", "C 1µF 0805"},
		{"C1", "100μF 50V", "CP_Radial_D8.0mm_P3.50mm", "C 100µF 50V CP Radial D8.0mm"},
		{"TP4", "GND", "TestPoint_Keystone_Miniature_5015_SurfaceMount", "TP Keystone 5015"},
		{"TP1", "I^{2}C_{0}_SDA", "TestPoint_Keystone_Miniature_5015_SurfaceMount", "TP Keystone 5015"},
		{"SW2", "Boot", "SW_Push_1P1T_NO_CK_KMR2", "SW Push CK KMR2"},
		{"LED1", "3V3", "LED_0805_2012Metric", "LED 0805"},
		{"D4", "WS2812B-2020", "LED_WS2812B-2020_PLCC4_2.0x2.0mm", "LED WS2812B-2020 PLCC4"},
		{"D1", "PTVS26VP1UP", "D_SOD-128", "D PTVS26VP1UP SOD-128"},
		{"U4", "AP2112K-3.3", "SOT-23-5", "U AP2112K-3.3 SOT-23-5"},
		{"U5", "INA238", "VSSOP-10_3x3mm_P0.5mm", "U INA238 VSSOP-10"},
		{"U3", "TSR2-2450N", "Converter_DCDC_TRACO_TSR2-24xxN_TSR2-24xxxN_THT", "U TSR2-2450N"},
		{"U1", "ESP32-S3-WROOM-1", "ESP32-S3-WROOM-1", "U ESP32-S3-WROOM-1"},
		{"J10", "I^{2}C", "JST_PH_B4B-PH-K_1x04_P2.00mm_Vertical", "J JST PH B4B-PH-K 1x04"},
		{"J20", "UART", "JST_PH_B4B-PH-K_1x04_P2.00mm_Vertical", "J JST PH B4B-PH-K 1x04"},
		{"J1", "12-24V", "AMASS_XT30U-M_1x02_P5.0mm_Vertical", "J AMASS XT30U-M 1x02"},
		{"J18", "Servo", "PinHeader_1x03_P2.54mm_Vertical_SMD_Pin1Left", "J PinHeader 1x03"},
		{"J16", "CUI_UJ20-C-V-C-3-SMT-TR", "CUI_UJ20-C-V-C-3-SMT-TR", "J CUI_UJ20-C-V-C-3-SMT-TR"},
		{"F1", "Fuse 5A", "Fuseholder_Blade_Mini_Keystone_3568", "F Fuseholder Blade Mini Keystone 3568"},
	}
	for _, c := range cases {
		got := Render(DefaultTemplate, Extract([]string{c.ref}, c.val, c.fp))
		if got != c.want {
			t.Errorf("%s %q %s:\n  got  %q\n  want %q", c.ref, c.val, c.fp, got, c.want)
		}
	}
}

func TestRenderTemplate(t *testing.T) {
	f := Fields{Prefix: "R", Value: "2.7kΩ", Package: "0805"}
	for tmpl, want := range map[string]string{
		"{value} {package} {prefix}": "2.7kΩ 0805 R",
		"{prefix}{value}":            "R2.7kΩ",
		"{prefix} {nope} {value}":    "R 2.7kΩ",
		"  {prefix}   {mpn} {value}": "R 2.7kΩ",
	} {
		if got := Render(tmpl, f); got != want {
			t.Errorf("Render(%q) = %q, want %q", tmpl, got, want)
		}
	}
	for _, c := range []struct {
		f    Fields
		want string
	}{
		{Fields{Prefix: "U", MPN: "ESP32-S3-WROOM-1U-N16R8", Package: "ESP32-S3-WROOM-1"}, "U ESP32-S3-WROOM-1U-N16R8"},
		{Fields{Prefix: "U", MPN: "TSR2-2450N", Package: "TSR2_2450N"}, "U TSR2-2450N"},
		{Fields{Prefix: "U", MPN: "AP2112K-3.3", Package: "SOT-23-5"}, "U AP2112K-3.3 SOT-23-5"},
		// the assistant's version: part number in value and in package
		{Fields{Prefix: "U", Value: "ESP32-S3-WROOM-1U-N16R8", Package: "ESP32-S3-WROOM-1"}, "U ESP32-S3-WROOM-1U-N16R8"},
		{Fields{Prefix: "U", MPN: "ESP32-S3-WROOM-1", Value: "ESP32-S3-WROOM-1U-N16R8", Package: "ESP32-S3-WROOM-1"}, "U ESP32-S3-WROOM-1U-N16R8"},
		{Fields{Prefix: "R", Value: "1kΩ", Package: "0805"}, "R 1kΩ 0805"},
	} {
		if got := Render(DefaultTemplate, c.f); got != c.want {
			t.Errorf("Render(%+v) = %q, want %q", c.f, got, c.want)
		}
	}
	// the board says the family, the record the exact variant
	esp := Extract([]string{"U1"}, "ESP32-S3-WROOM-1", "ESP32-S3-WROOM-1")
	for rec, want := range map[string]string{
		"ESP32-S3-WROOM-1U-N16R8": "U ESP32-S3-WROOM-1U-N16R8",
		"":                        "U ESP32-S3-WROOM-1",
		"SOMETHING-ELSE-123":      "U ESP32-S3-WROOM-1", // unrelated: rules win
	} {
		if got := Render(DefaultTemplate, WithRecordMPN(esp, rec)); got != want {
			t.Errorf("record mpn %q: %q, want %q", rec, got, want)
		}
	}
	// no MPN from the rules (a resistor): the record's is not pulled in
	r := Extract([]string{"R1"}, "10k", "R_0805_2012Metric")
	if got := Render(DefaultTemplate, WithRecordMPN(r, "RC0805FR-0710KL")); got != "R 10kΩ 0805" {
		t.Errorf("resistor with record mpn: %q", got)
	}
}

func TestLabel(t *testing.T) {
	for _, c := range []struct {
		ref, value, fp, want string
	}{
		{"SW1", "Boot", "SW_Push_1P1T_NO_CK_KMR2", "Boot"},
		{"TP1", "GND", "TestPoint_Keystone_Miniature_5015_SurfaceMount", "GND"},
		{"D2", "3V3", "LED_0805_2012Metric", "3V3"},
		{"J3", "I^{2}C", "JST_PH_B4B-PH-K_1x04_P2.00mm_Vertical", "I^{2}C"},
		{"F1", "Fuse 5A", "Fuseholder_Blade_Mini_Keystone_3568", "Fuse 5A"},
		{"R1", "10kΩ", "R_0805_2012Metric", ""},
		{"C1", "100μF 50V", "CP_Radial_D8.0mm_P3.50mm", ""},
		{"U1", "AP2112K-3.3", "SOT-23-5", ""},
		{"U2", "ESP32-S3-WROOM-1", "ESP32-S3-WROOM-1", ""},
		{"R9", "?Ω", "R_0805_2012Metric", "?Ω"},
	} {
		if got := Label([]string{c.ref}, c.value, c.fp); got != c.want {
			t.Errorf("Label(%s %q) = %q, want %q", c.ref, c.value, got, c.want)
		}
	}
}
