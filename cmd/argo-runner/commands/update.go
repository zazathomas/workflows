package commands

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

func newUpdateCommand() *cobra.Command {
	var hostname, dir string
	var labels []string
	var insecure bool
	cmd := &cobra.Command{Use: "update", Short: "update this enrolled worker's hostname or capability labels", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		var patch api.UpdateMetadata
		if cmd.Flags().Changed("labels") {
			if err := api.ValidateRunnerLabels(labels); err != nil {
				return err
			}
			if labels == nil {
				labels = []string{}
			}
			patch.Labels = &labels
		}
		if cmd.Flags().Changed("hostname") {
			patch.Hostname = &hostname
		}
		if patch.Labels == nil && patch.Hostname == nil {
			return errors.New("specify --labels or --hostname")
		}
		creds, err := runner.LoadCredentials(dir)
		if err != nil {
			return err
		}
		key, err := creds.Key()
		if err != nil {
			return err
		}
		client, err := runnerClient(creds.ServerURL, key, creds.RunnerID, insecure)
		if err != nil {
			return err
		}
		return client.Update(cmd.Context(), patch)
	}}
	cmd.Flags().StringSliceVar(&labels, "labels", nil, "replacement capability labels; an empty list clears them")
	cmd.Flags().StringVar(&hostname, "hostname", "", "replacement hostname")
	cmd.Flags().StringVar(&dir, "credentials-dir", envOr("ARGO_RUNNER_CREDENTIALS_DIR", "/etc/argo-runner"), "directory holding the enrolled identity")
	cmd.Flags().BoolVar(&insecure, "insecure-skip-tls-verify", envBool("ARGO_RUNNER_INSECURE_SKIP_TLS_VERIFY"), "skip broker certificate verification")
	return cmd
}
