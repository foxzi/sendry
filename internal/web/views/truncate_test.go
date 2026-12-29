package views

import "testing"

func TestCutByCharacters(t *testing.T) {
	truncate := funcs["truncate"].(func(string, int) string)
	for in, want := range map[string]string{
		"Подтвердите регистрацию":                            "Подтвердите регистрацию", // 23 letters, 45 bytes
		"Подтвердите регистрацию на сайте магазина":          "Подтвердите регистрацию на сайте магазин...",
		"Подтвердите регистрацию на нашем сайте, пожалуйста": "Подтвердите регистрацию на нашем сайте,...",
		"": "",
	} {
		if got := truncate(in, 40); got != want {
			t.Errorf("truncate(%q) = %q, want %q", in, got, want)
		}
	}
	if got := funcs["slice"].(func(string, int, int) string)("Привет", 1, 3); got != "ри" {
		t.Errorf("slice = %q", got)
	}
}
