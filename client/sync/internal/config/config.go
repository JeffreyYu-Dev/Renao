package config

import (
	"log"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

type Environment struct {
	DatabaseName string `env:"DATABASE_NAME,required"`
}

func LoadEnv() Environment {
	err := godotenv.Load()

	if err != nil {
		log.Fatal("Err loading .env file")
	}

	cfg, err := env.ParseAs[Environment]()

	if err != nil {
		log.Fatal("Invalid Environment Variables: ", err)
	}

	return cfg
}
