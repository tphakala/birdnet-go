package classifier

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseBirdNETV3Labels(t *testing.T) {
	t.Parallel()

	const bom = "\uFEFF"

	tests := []struct {
		name string
		data string
		want []string
	}{
		{
			name: "scientific and common name pairs",
			data: "Turdus merula_Eurasian Blackbird\nParus major_Great Tit\n",
			want: []string{"Turdus merula_Eurasian Blackbird", "Parus major_Great Tit"},
		},
		{
			name: "strips utf-8 bom on first line only",
			data: bom + "Turdus merula_Eurasian Blackbird\nParus major_Great Tit\n",
			want: []string{"Turdus merula_Eurasian Blackbird", "Parus major_Great Tit"},
		},
		{
			name: "skips blank and whitespace-only lines",
			data: "Turdus merula_Eurasian Blackbird\n\n   \nParus major_Great Tit\n",
			want: []string{"Turdus merula_Eurasian Blackbird", "Parus major_Great Tit"},
		},
		{
			name: "trims surrounding whitespace and CR",
			data: "  Turdus merula_Eurasian Blackbird  \r\nParus major_Great Tit\r\n",
			want: []string{"Turdus merula_Eurasian Blackbird", "Parus major_Great Tit"},
		},
		{
			name: "no trailing newline",
			data: "Turdus merula_Eurasian Blackbird",
			want: []string{"Turdus merula_Eurasian Blackbird"},
		},
		{
			name: "empty input yields no labels",
			data: "",
			want: nil,
		},
		{
			// A stray header is NOT skipped: it is returned as a label so the count
			// mismatch surfaces at model load instead of silently shifting labels.
			name: "does not skip a header line",
			data: "idx;id;sci_name;com_name\nTurdus merula_Eurasian Blackbird\n",
			want: []string{"idx;id;sci_name;com_name", "Turdus merula_Eurasian Blackbird"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseBirdNETV3Labels([]byte(tt.data))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestParseBirdNETV3Labels_LargeFile checks that a label file larger than the
// scanner's initial buffer (labelScannerInitialBufBytes) is parsed without
// truncation and keeps its order, so the lines around the first buffer boundary
// still come back whole. The input stops at the first whole line past that
// boundary.
func TestParseBirdNETV3Labels_LargeFile(t *testing.T) {
	t.Parallel()

	var sb strings.Builder
	n := 0
	for sb.Len() <= labelScannerInitialBufBytes {
		fmt.Fprintf(&sb, "Genus%d_Common %d\n", n, n)
		n++
	}
	got, err := ParseBirdNETV3Labels([]byte(sb.String()))
	require.NoError(t, err)
	require.Len(t, got, n)
	// Order is preserved: spot-check first, middle, and last labels.
	assert.Equal(t, "Genus0_Common 0", got[0])
	mid := n / 2
	assert.Equal(t, fmt.Sprintf("Genus%d_Common %d", mid, mid), got[mid])
	assert.Equal(t, fmt.Sprintf("Genus%d_Common %d", n-1, n-1), got[n-1])
}
