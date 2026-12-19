package config

import (
	"strings"
	"testing"
)

func TestValidateJWTSecrets(t *testing.T) {
	long := strings.Repeat("a", minSecretLength)
	other := strings.Repeat("b", minSecretLength)

	tests := []struct {
		name            string
		access, refresh string
		wantErr         bool
	}{
		{"long and different", long, other, false},
		{"access too short", long[1:], other, true},
		{"refresh too short", long, other[1:], true},
		{"same secret twice", long, long, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{JWTAccessSecret: tt.access, JWTRefreshSecret: tt.refresh}
			if err := c.validate(); (err != nil) != tt.wantErr {
				t.Errorf("validate() = %v, want error: %v", err, tt.wantErr)
			}
		})
	}
}
