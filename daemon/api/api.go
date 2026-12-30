package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"
)

type ExternalApi struct {
	Providers map[string]*oauth2.Config
	// Router * gin.Engine
}

func NewRouter() *gin.Engine {
	return gin.Default()
}

// 10 minutes
const MAX_AGE = 60 * 10

type AuthUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
}

func (api *ExternalApi) Router(r *gin.Engine) {
	// TODO: change to del
	r.GET("/auth/logout", func(c *gin.Context) {
		// need to remove our login
		c.SetSameSite(http.SameSiteLaxMode)

		c.SetCookie("session", "", -1, "/", "", false, true)
		c.Redirect(http.StatusSeeOther, "/")
	})

	auth := r.Group("/auth/:provider")
	// logout

	// login
	auth.GET("", func(c *gin.Context) {
		providerConf, ok := api.Providers[c.Param("provider")]

		if !ok {
			c.String(http.StatusNotFound, "Unknown Provider")
			return
		}

		state := rand.Text()
		verifier := oauth2.GenerateVerifier()

		c.SetSameSite(http.SameSiteLaxMode)

		// max age
		// TODO: in prod false must become true for https
		c.SetCookie("state", state, MAX_AGE, "/", "", false, true)
		c.SetCookie("verifier", verifier, MAX_AGE, "/", "", false, true)

		url := providerConf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))

		c.Redirect(http.StatusFound, url)
	})

	// callback
	auth.GET("/callback", func(c *gin.Context) {
		providerConf, ok := api.Providers[c.Param("provider")]

		if !ok {
			c.String(http.StatusNotFound, "Unknown Provider")
			return
		}

		state, stateErr := c.Cookie("state")
		verifier, verifierErr := c.Cookie("verifier")

		c.SetSameSite(http.SameSiteLaxMode)

		c.SetCookie("state", "", -1, "/", "", false, true)
		c.SetCookie("verifier", "", -1, "/", "", false, true)

		if stateErr != nil || verifierErr != nil || state == "" || state != c.Query("state") {
			c.String(http.StatusBadRequest, "invalid state")
			return
		}

		code := c.Query("code")

		if code == "" {
			c.String(http.StatusBadRequest, "login cancelled")
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
		defer cancel()

		token, err := providerConf.Exchange(ctx, code, oauth2.VerifierOption(verifier))
		if err != nil {
			log.Println("exchange:", err)
			c.String(http.StatusUnauthorized, "login failed")
			return
		}

		resp, err := providerConf.Client(ctx, token).Get("https://api.github.com/user")

		if err != nil {
			log.Println("get user:", err)
			c.String(http.StatusBadGateway, "could not reach github")
			return
		}

		defer resp.Body.Close()

		var user AuthUser
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&user) != nil || user.ID == 0 {
			log.Println("this is the user", user)
			c.String(http.StatusBadGateway, "could not read github user")
			return
		}

		log.Println("this is the user", user)

		// create session

		// in the database

	})

}
