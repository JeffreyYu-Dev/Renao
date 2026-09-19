package database

import (
	"client/sync/config"
	"log"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type Database struct {
	connection *gorm.DB
}

func Create() *Database {
	return &Database{}
}

func (db *Database) Open() {

	cfg := config.LoadEnv()

	conn, err := gorm.Open(sqlite.Open(cfg.DatabaseName), &gorm.Config{})

	if err != nil {
		log.Fatal("Failed to connect to database: ", err)
	}

	db.connection = conn
}

func (db *Database) migrate(v ...any) {
	db.connection.AutoMigrate(v...)
}

func (db *Database) Close() {
	sqlDB, err := db.connection.DB()
	if err != nil {
		log.Print("Failed to get underlying sql.DB: ", err)
		return
	}

	if err := sqlDB.Close(); err != nil {
		log.Print("Failed to close database connection: ", err)
		return
	}

	log.Print("Closing connection to database")
}
