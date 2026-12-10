package config

import (
	"context"
	"encoding/json"
	"errors"
	"family-assistant/pkg/logger"
	"family-assistant/utils"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/spf13/viper"
)

func GetAppConf(key string, def any, rdbCache *redis.Client) any {
	var cache bool

	cacheKey := utils.RedisAppConf
	appConf := make(map[string]string)
	var getNewConfig bool
	if consul := utils.GetEnv("CONSUL", ""); consul != "" {
		cache = utils.NormalizeKey(utils.GetEnv("CACHE", "")) == "on" && rdbCache != nil
		getNewConfig = true
		if cache {
			getNewConfig = readCachedAppConf(rdbCache, cacheKey, appConf)
		}
		if getNewConfig {
			loadConsulAppConf(consul, appConf)
		}
	} else {
		loadFileAppConf(appConf)
	}

	if len(appConf) > 0 {
		exportAppConf(appConf)
		if cache && getNewConfig {
			go func(rdbCache *redis.Client, cacheKey string, data map[string]string) {
				if cacheData, err := json.Marshal(data); err == nil {
					ttl := utils.GetEnv("TTL_CACHE_CONFIG_APP", time.Duration(60*60*24)) * time.Second
					_ = rdbCache.Set(context.Background(), cacheKey, string(cacheData), ttl).Err()
				}
			}(rdbCache, cacheKey, appConf)
		}
	}

	return utils.GetEnv(key, def)
}

// readCachedAppConf fills appConf from the cache and reports whether a fresh load is needed.
func readCachedAppConf(rdbCache *redis.Client, cacheKey string, appConf map[string]string) bool {
	jsonAppConf, err := rdbCache.Get(context.Background(), cacheKey).Result()
	if err != nil {
		return errors.Is(err, redis.Nil)
	}
	if err = json.Unmarshal([]byte(jsonAppConf), &appConf); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("utils.GetAppConf; Unmarshal conf from cache; %s; error: %+v;", jsonAppConf, err))
		return true
	}
	return false
}

func loadConsulAppConf(consul string, appConf map[string]string) {
	consulPath := fmt.Sprintf("%s/%s", utils.GetEnv("CONSUL_PATH", ""), utils.GetEnv("APP_ENV", ""))
	runtimeViper := viper.New()
	if err := runtimeViper.AddRemoteProvider("consul", consul, consulPath); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("utils.GetAppConf; AddRemoteProvider: %s/%s; error: %+v;", consul, consulPath, err))
	}
	runtimeViper.SetConfigType("json")
	if err := runtimeViper.ReadRemoteConfig(); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("utils.GetAppConf; Loading config: %s/%s; error: %+v;", consul, consulPath, err))
	} else if err = runtimeViper.Unmarshal(&appConf); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("utils.GetAppConf; Loading congif: %s/%s; error: unable to decode into map, %+v;", consul, consulPath, err))
	}
}

func loadFileAppConf(appConf map[string]string) {
	configName := "app"
	pathConfig := utils.GetEnv("APP_CONFIG", "")
	if pathConfig == "" {
		pathConfig = "config"
		configName = utils.GetEnv("APP_ENV", "")
	}

	viper.AddConfigPath(pathConfig)
	viper.SetConfigType("env")
	viper.SetConfigName(configName)

	if err := viper.ReadInConfig(); err != nil {
		logger.WriteLog(logger.LogLevelError, fmt.Sprintf("utils.GetAppConf; Loading config: %s - %s.env; error:  %+v;", pathConfig, configName, err))
	} else {
		_ = viper.Unmarshal(&appConf)
	}
}

// exportAppConf sets env vars from appConf unless its config_id is already active.
func exportAppConf(appConf map[string]string) {
	if _, ok := appConf["config_id"]; !ok {
		appConf["config_id"] = uuid.NewString()
	}
	if appConf["config_id"] == utils.GetEnv("CONFIG_ID", "") {
		return
	}
	for k, v := range appConf {
		if err := os.Setenv(utils.NormalizeUpperKey(k), v); err != nil {
			logger.WriteLog(logger.LogLevelError, fmt.Sprintf("failed to set app config %s: %v", k, err))
		}
	}
}
