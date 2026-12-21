package artifactrules

import (
	"strings"
	"testing"
)

func TestInjectBanner_UTF8ByteLengthChangingRunes(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "turkish capital dotted I expanding under bytes.ToLower",
			in:   "<html><body>" + strings.Repeat("İ", 20) + "</body></html>",
			want: "<html><body>" + strings.Repeat("İ", 20) + BannerHTML + "</body></html>",
		},
		{
			name: "kelvin sign shrinking under bytes.ToLower",
			in:   "<html><body>300K temperature</BODY></html>",
			want: "<html><body>300K temperature" + BannerHTML + "</BODY></html>",
		},
		{
			name: "multiple closing body tags injects before last one",
			in:   "<html><body>İ<script>var s='</body>';</script></BoDy></html>",
			want: "<html><body>İ<script>var s='</body>';</script>" + BannerHTML + "</BoDy></html>",
		},
		{
			name: "no closing body tag appends banner",
			in:   "<p>İstanbul</p>",
			want: "<p>İstanbul</p>" + BannerHTML,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := string(InjectBanner([]byte(tc.in)))
			if got != tc.want {
				t.Fatalf("InjectBanner(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}
