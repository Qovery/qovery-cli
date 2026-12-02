package utils

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qovery/qovery-client-go"
)

func TestCustomDomainErrorPrintsTheStatusOfA400(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/problem+json")
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(writer, `{"title":"Bad Request","detail":"domain already used"}`)
	}))
	t.Cleanup(server.Close)
	configuration := qovery.NewConfiguration()
	configuration.Servers = qovery.ServerConfigurations{{URL: server.URL}}
	client := qovery.NewAPIClient(configuration)

	_, res, err := client.ApplicationCustomDomainAPI.CreateApplicationCustomDomain(context.Background(), "app-1").
		CustomDomainRequest(qovery.CustomDomainRequest{Domain: "www.example.com"}).Execute()

	if err == nil || CustomDomainError(res, err).Error() != "400 Bad Request" {
		t.Fatalf("expected the bare status line, got %v", CustomDomainError(res, err))
	}
}

func TestCustomDomainErrorKeepsOtherErrors(t *testing.T) {
	res := &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found"}
	err := io.ErrUnexpectedEOF
	if CustomDomainError(res, err) != err || CustomDomainError(nil, err) != err || CustomDomainError(res, nil) != nil {
		t.Fatal("expected errors other than a 400 to be kept as they are")
	}
}
