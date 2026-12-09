package build

import (
	"strings"
	"testing"
)

// A worker has no port. Its generated image must not expose one or carry an HTTP
// health check, because Dockyard would probe a socket the process never opens.
func TestStripPortContractRemovesExposeAndHealthcheck(t *testing.T) {
	body := strings.Join([]string{
		"FROM python:3.11-slim",
		"WORKDIR /app",
		"ENV PORT=8080",
		"EXPOSE 8080",
		`HEALTHCHECK --interval=15s CMD python -c "print(1)"`,
		`CMD ["python","worker.py"]`,
		"",
	}, "\n")
	got := stripPortContract(body)
	if strings.Contains(got, "EXPOSE") {
		t.Errorf("portless image still exposes a port:\n%s", got)
	}
	if strings.Contains(got, "HEALTHCHECK") {
		t.Errorf("portless image still declares a health check:\n%s", got)
	}
	if !strings.Contains(got, `CMD ["python","worker.py"]`) || !strings.Contains(got, "FROM python:3.11-slim") {
		t.Errorf("stripping must not remove the build definition:\n%s", got)
	}
}
