package cmd

import (
	"bytes"
	"testing"

	// "github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
)

func TestStartCMD(t *testing.T) {
	tests := []struct {
		name        string
		expectedUse string
		expectedShort string
		flags       []string
	}{
		{
			name:        "success - command created with correct properties",
			expectedUse: "start",
			expectedShort: "Start the data server",
			flags:       []string{flagNameOfConfigFilepath},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Execute the function
			cmd := StartCMD()

			// Verify command properties
			assert.Equal(t, tt.expectedUse, cmd.Use)
			assert.Equal(t, tt.expectedShort, cmd.Short)
			assert.NotNil(t, cmd.RunE)

			// Verify flags are attached
			for _, flagName := range tt.flags {
				assert.NotNil(t, cmd.Flags().Lookup(flagName), "flag %s should be attached", flagName)
			}

			// Test command execution
			output := bytes.NewBufferString("")
			cmd.SetOut(output)
			cmd.SetErr(output)
			err := cmd.Execute()
			assert.NoError(t, err)
			assert.Contains(t, output.String(), "tcip-chainmaker exit")
		})
	}
}

