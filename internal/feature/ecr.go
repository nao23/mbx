package feature

import (
	_ "embed"
	"errors"

	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/secret"
	"github.com/nao23/mbx/internal/shell"
)

//go:embed ecr.sh
var ecrScript string

func ecrSecret(cfg *config.Config) *Secret {
	e := cfg.Docker.ECR
	return &Secret{Env: "ECR_TOKEN", Hosts: []string{e.Registry}, Source: e.SecretSource}
}

func newECR(cfg *config.Config) (*Feature, error) {
	e := cfg.Docker.ECR
	if !e.Enabled {
		return nil, nil
	}
	if !cfg.Docker.Enabled {
		return nil, errors.New("docker.ecr requires docker (docker.enabled)")
	}
	if e.Registry == "" {
		return nil, errors.New("docker.ecr.registry is not set")
	}
	if e.SecretSource == (secret.Source{}) {
		return nil, errors.New("docker.ecr.secret_source is not set")
	}
	region := config.ECRRegion(e.Registry)
	f := &Feature{
		Name:   "docker.ecr",
		Secret: ecrSecret(cfg),
		Allow:  []string{e.Registry + ":tcp:443"},
		Setup: &Setup{
			"Log in to ECR ($ECR_TOKEN is a placeholder, swapped for the real value on send)",
			"ECR_REGISTRY=" + shell.Quote(e.Registry) + "\n" + ecrScript,
		},
	}
	// Image layer downloads are redirected to the region's S3 bucket
	if region != "" {
		f.Allow = append(f.Allow, "prod-"+region+"-starport-layer-bucket.s3."+region+".amazonaws.com:tcp:443")
	}
	return f, nil
}
