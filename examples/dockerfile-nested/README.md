# dockerfile-nested

A fixture for the second historical defect: the build definition exists, but not
where the project configuration says it is.

```
dockerfile-nested/
  deploy/Dockerfile      the real build definition
  public/index.html      what the container serves
  README.md
```

The regression scenario configures a project with `build_config.dockerfile =
"Dockerfile"` (the repository root, where nothing exists) and expects Dockyard to
diagnose `dockerfile_invalid`, resolve the path to `deploy/Dockerfile`, rebuild
and verify the result without human intervention.
