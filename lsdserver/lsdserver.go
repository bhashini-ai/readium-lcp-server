// Copyright 2017 European Digital Reading Lab. All rights reserved.
// Licensed to the Readium Foundation under one or more contributor license agreements.
// Use of this source code is governed by a BSD-style license
// that can be found in the LICENSE file exposed on Github (readium) in the project repository.

package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"

	auth "github.com/abbot/go-http-auth"
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/mattn/go-sqlite3"
	_ "github.com/microsoft/go-mssqldb"

	"github.com/readium/readium-lcp-server/config"
	"github.com/readium/readium-lcp-server/internal/database"
	"github.com/readium/readium-lcp-server/internal/hosting"
	licensestatuses "github.com/readium/readium-lcp-server/license_statuses"
	"github.com/readium/readium-lcp-server/logging"
	apilsd "github.com/readium/readium-lcp-server/lsdserver/api"
	lsdserver "github.com/readium/readium-lcp-server/lsdserver/server"
	"github.com/readium/readium-lcp-server/transactions"
)

func main() {
	var config_file string
	var readonly bool = false
	var err error

	if config_file = os.Getenv("READIUM_LSDSERVER_CONFIG"); config_file == "" {
		config_file = "config.yaml"
	}

	managed, exit := hosting.Configure("lsd", config_file, false)
	if exit {
		return
	}

	readonly = config.Config.LsdServer.ReadOnly

	err = config.SetPublicUrls()
	if err != nil {
		panic(err)
	}

	db, err := database.Open("lsd", config.Config.LsdServer.Database)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	hist, err := licensestatuses.Open(db)
	if err != nil {
		panic(err)
	}

	trns, err := transactions.Open(db)
	if err != nil {
		panic(err)
	}

	authFile := config.Config.LsdServer.AuthFile
	if authFile == "" {
		panic("Must have passwords file")
	}

	_, err = os.Stat(authFile)
	if err != nil {
		panic(err)
	}

	if managed && os.Args[1] == "check" {
		return
	}
	htpasswd := auth.HtpasswdFileProvider(authFile)
	authenticator := auth.NewBasicAuthenticator("Basic Realm", htpasswd)

	// the server will behave strangely, to test the resilience of LCP compliant apps
	goofyMode := config.Config.GoofyMode

	// if the logging key is set, logs will be sent to a file and/or Slack channel for test purposes
	err = logging.Init(config.Config.Logging)
	if err != nil {
		panic(err)
	}

	HandleSignals()

	parsedPort := strconv.Itoa(config.Config.LsdServer.Port)
	if !readonly && licensestatuses.PostgreSQL(hist) {
		if config.Config.LcpServer.PublicBaseUrl == "" {
			log.Fatal("LCP update URL required")
		}
		go apilsd.RecoverChanges(hist)
	}
	s := lsdserver.New(":"+parsedPort, readonly, goofyMode, &hist, &trns, authenticator)
	if managed {
		hosting.Attach(&s.Server, authenticator, db, "lsd", nil)
	}
	if readonly {
		log.Println("License status server running in readonly mode on port " + parsedPort)
	} else {
		log.Println("License status server running on port " + parsedPort)
	}
	log.Println("Public base URL=" + config.Config.LsdServer.PublicBaseUrl)

	if err := s.ListenAndServe(); err != nil {
		log.Println("Error " + err.Error())
	}

}

func HandleSignals() {
	sigChan := make(chan os.Signal, 1)
	go func() {
		stacktrace := make([]byte, 1<<20)
		for sig := range sigChan {
			switch sig {
			case syscall.SIGQUIT:
				length := runtime.Stack(stacktrace, true)
				fmt.Println(string(stacktrace[:length]))
			case syscall.SIGINT:
				fallthrough
			case syscall.SIGTERM:
				fmt.Println("Shutting down...")
				os.Exit(0)
			}
		}
	}()

	signal.Notify(sigChan, syscall.SIGQUIT, syscall.SIGINT, syscall.SIGTERM)
}
