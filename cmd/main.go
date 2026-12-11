package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/AkaraChen/hyper-net/hyper"
)

type greetInput struct {
	Name  string `path:"name" doc:"Name to greet"`
	Upper bool   `query:"upper" doc:"Uppercase the greeting"`
}

type greetOutput struct {
	Body struct {
		Message string `json:"message" doc:"Greeting message"`
	}
}

type echoInput struct {
	Body struct {
		Message string `json:"message" minLength:"1" doc:"Message to echo"`
	}
}

type echoOutput struct {
	Body struct {
		Echo string `json:"echo" doc:"Echoed message"`
	}
}

func main() {
	// OpenAPI docs and spec are served automatically on root instances:
	//   GET /docs         - Interactive API documentation UI
	//   GET /openapi.json - OpenAPI 3.1 JSON specification
	//
	// Set OTEL_EXPORTER_OTLP_ENDPOINT (or configure HyperOption.OTel)
	// to export traces, metrics, and slog logs automatically via OTLP/HTTP.
	server := hyper.New(hyper.HyperOption{
		Middlewares: []hyper.Middleware{
			hyper.Logger{},
			hyper.NewEnvironmentContextMiddleware("dev"),
		},
		OpenAPI: &hyper.OpenAPIOption{
			Title:   "Hyper Net API",
			Version: "1.0.0",
		},
	})

	server.Get(
		"/",
		func(c *hyper.Context) {
			c.Header.Set(hyper.HeaderContentType, hyper.MIMETextPlain)
			c.Text([]byte("<h1>Hello World!</h1>"))
		},
	)
	server.Get(
		"/health",
		func(c *hyper.Context) {
			c.JSON(map[string]interface{}{
				"status": "ok",
				"env":    hyper.EnvironmentFromContext(c),
			})
		},
	)

	// Strongly-typed Huma route with automatic OpenAPI schema & validation.
	hyper.Get(server, "/greet/{name}", func(ctx context.Context, input *greetInput) (*greetOutput, error) {
		slog.InfoContext(ctx, "greeting user", slog.String("name", input.Name), slog.Bool("upper", input.Upper))
		msg := fmt.Sprintf("Hello, %s!", input.Name)
		if input.Upper {
			msg = fmt.Sprintf("HELLO, %s!", input.Name)
		}
		out := &greetOutput{}
		out.Body.Message = msg
		return out, nil
	})

	v1 := hyper.New(hyper.HyperOption{Group: "/v1"})
	v1.Get(
		"/hello/{name}",
		func(c *hyper.Context) {
			slog.InfoContext(c, "classic v1 greeting", slog.String("name", c.PathValue("name")))
			c.Text([]byte(fmt.Sprintf("Hello %s!", c.PathValue("name"))))
		},
	)
	hyper.Post(v1, "/echo", func(ctx context.Context, input *echoInput) (*echoOutput, error) {
		slog.InfoContext(ctx, "echoing message", slog.Int("length", len(input.Body.Message)))
		out := &echoOutput{}
		out.Body.Echo = input.Body.Message
		return out, nil
	})

	server.Mount(v1)
	server.Start(":8080")
}
