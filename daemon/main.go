package main

import (
	"daemon/api"
	"database/sql"
	"os"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
)

type daemon struct {
	db *sql.DB
	// syncEngine
	// server
}

type session struct{}

func main() {
	// start the api

	r := gin.Default()

	api := api.ExternalApi{
		Providers: map[string]*oauth2.Config{
			"github": {
				ClientID:     "Ov23liENmHMVETmIM9Ax",
				ClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
				Endpoint:     github.Endpoint,
				RedirectURL:  "http://localhost:8080/auth/github/callback",

				Scopes: []string{"read:user"},
			},
		},
	}

	api.Router(r)
	r.Run(":8080")

}
