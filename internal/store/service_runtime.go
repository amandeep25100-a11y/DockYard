package store

import "context"

// LiveContainersForService returns the containers of a service that have not been
// removed, newest first. It joins through service_deployments so a container is
// attributed to the service it was started for, not by name guessing.
func (s *Store) LiveContainersForService(ctx context.Context, serviceID string) ([]ContainerRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.deployment_id, COALESCE(c.service_name,''), c.docker_id, c.name,
		       c.host_port, c.internal_port, c.state, COALESCE(c.health,''), c.exit_code,
		       COALESCE(c.restart_count,0), COALESCE(c.stop_reason,''), c.created_at, c.updated_at, c.removed_at
		FROM containers c
		JOIN service_deployments sd
		  ON sd.deployment_id = c.deployment_id AND sd.service_name = c.service_name
		WHERE sd.service_id = $1::uuid AND c.removed_at IS NULL
		ORDER BY c.created_at DESC`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ContainerRecord{}
	for rows.Next() {
		var c ContainerRecord
		if err := rows.Scan(&c.ID, &c.DeploymentID, &c.ServiceName, &c.DockerID, &c.Name,
			&c.HostPort, &c.InternalPort, &c.State, &c.Health, &c.ExitCode,
			&c.RestartCount, &c.StopReason, &c.CreatedAt, &c.UpdatedAt, &c.RemovedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ServiceDeploymentsForService is the deployment history of one service.
func (s *Store) ServiceDeploymentsForService(ctx context.Context, serviceID string, limit int) ([]ServiceDeployment, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT sd.id, sd.deployment_id, COALESCE(sd.service_id::text,''), sd.service_name, sd.service_type,
		       sd.image_tag, sd.image_digest, sd.image_size_bytes, sd.state, sd.internal_port, sd.host_port,
		       sd.health_path, sd.is_public, COALESCE(sd.build_config,'{}'::jsonb), COALESCE(sd.error,''),
		       sd.build_started_at, sd.build_finished_at, sd.started_at, sd.ready_at, sd.created_at, sd.updated_at,
		       COALESCE(d.number,0), COALESCE(d.created_at, sd.created_at)
		FROM service_deployments sd
		JOIN deployments d ON d.id = sd.deployment_id
		WHERE sd.service_id = $1::uuid
		ORDER BY d.number DESC
		LIMIT $2`, serviceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServiceDeployment{}
	for rows.Next() {
		var sd ServiceDeployment
		if err := rows.Scan(&sd.ID, &sd.DeploymentID, &sd.ServiceID, &sd.ServiceName, &sd.ServiceType,
			&sd.ImageTag, &sd.ImageDigest, &sd.ImageSizeBytes, &sd.State, &sd.InternalPort, &sd.HostPort,
			&sd.HealthPath, &sd.IsPublic, &sd.BuildConfig, &sd.Error,
			&sd.BuildStartedAt, &sd.BuildFinishedAt, &sd.StartedAt, &sd.ReadyAt, &sd.CreatedAt, &sd.UpdatedAt,
			&sd.DeploymentNumber, &sd.DeploymentCreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sd)
	}
	return out, rows.Err()
}
