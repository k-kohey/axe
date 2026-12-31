package platform

import "testing"

func TestLaunchedPID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, output string
		want         int
	}{
		{"only the process", "com.example.Hoge: 4242\n", 4242},
		{"among warnings", "objc[1]: Class A is implemented twice: 7\ncom.example.Hoge: 4242\nnote: 9\n", 4242},
		{"another app", "com.example.Fuga: 4242\n", 0},
		{"no number", "com.example.Hoge: started\n", 0},
		{"nothing", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := LaunchedPID([]byte(tt.output), "com.example.Hoge"); got != tt.want {
				t.Errorf("LaunchedPID = %d, want %d", got, tt.want)
			}
		})
	}
}
