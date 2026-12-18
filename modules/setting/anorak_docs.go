// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/util"
)

// AnorakDocsSettings are the [anorak.docs] limits of the docs and artifacts store
// and its [storage.anorak_docs] storage.
type AnorakDocsSettings struct {
	Storage          *Storage
	MaxFileSize      int64    // bytes, for docs and artifacts alike
	MaxDocsSize      int64    // bytes of kept doc revisions per repo, -1 for no limit
	MaxArtifactsSize int64    // bytes of kept artifact revisions per repo, -1 for no limit
	MaxPersonalSize  int64    // bytes of kept revisions in each person's own Drive, -1 for no limit, 0 for no personal Drives
	MaxRevisions     int      // revisions kept per file, 0 for all; on local storage only Markdown and text docs keep history
	AllowedTypes     []string // media types a doc may have, any when empty; artifacts take any
	WebDAV           bool     // the Drive mounts as a network drive at /-/drive/
	BinDays          int      // days a deleted Drive file stays in Deleted files before it goes for good

	IndexerPath    string        // the Drive search index
	MaxTextSize    int64         // bytes of text read per file; the rest isn't searchable
	ExtractTimeout time.Duration // how long reading one file's text may take

	ShareCheckInterval time.Duration // how often the background check walks each Drive on a share
	ShareMaxFiles      int           // files the background check walks per Drive on a share

	MaxSourcePages int // the highest page cap an outside source may set, 0 for no outside sources
	MaxSources     int // outside sources per person
}

// OutsideSourcesOn reports whether people may add outside sources to Drive search.
func (s *AnorakDocsSettings) OutsideSourcesOn() bool { return s.MaxSourcePages > 0 && s.MaxSources > 0 }

var AnorakDocs AnorakDocsSettings

func loadAnorakDocsFrom(rootCfg ConfigProvider) (err error) {
	sec := rootCfg.Section("anorak.docs")
	if AnorakDocs.MaxFileSize, err = anorakDocsBytes(sec, "MAX_FILE_SIZE", 1024*1024*1024, false); err != nil {
		return err
	}
	if AnorakDocs.MaxDocsSize, err = anorakDocsBytes(sec, "MAX_DOCS_SIZE", 10*1024*1024*1024, true); err != nil {
		return err
	}
	if AnorakDocs.MaxArtifactsSize, err = anorakDocsBytes(sec, "MAX_ARTIFACTS_SIZE", 1024*1024*1024, true); err != nil {
		return err
	}
	if strings.TrimSpace(sec.Key("MAX_PERSONAL_SIZE").String()) == "0" {
		AnorakDocs.MaxPersonalSize = 0
	} else if AnorakDocs.MaxPersonalSize, err = anorakDocsBytes(sec, "MAX_PERSONAL_SIZE", 10*1024*1024*1024, true); err != nil {
		return err
	}
	AnorakDocs.MaxRevisions = 10
	if sec.HasKey("MAX_REVISIONS") {
		n, err := strconv.Atoi(strings.TrimSpace(sec.Key("MAX_REVISIONS").String()))
		if err != nil || n < 0 {
			return fmt.Errorf("[anorak.docs] MAX_REVISIONS must be 0 or more, found %q", sec.Key("MAX_REVISIONS").String())
		}
		AnorakDocs.MaxRevisions = n
	}
	if AnorakDocs.BinDays, err = anorakDocsCount(sec, "BIN_DAYS", 30, 3650); err != nil {
		return err
	} else if AnorakDocs.BinDays == 0 {
		return fmt.Errorf("[anorak.docs] BIN_DAYS must be a number from 1 to 3650, found %q", sec.Key("BIN_DAYS").String())
	}
	AnorakDocs.AllowedTypes = nil
	for t := range strings.SplitSeq(sec.Key("ALLOWED_TYPES").String(), ",") {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			AnorakDocs.AllowedTypes = append(AnorakDocs.AllowedTypes, t)
		}
	}
	AnorakDocs.WebDAV = sec.Key("WEBDAV").MustBool(true)
	if AnorakDocs.ShareCheckInterval = sec.Key("SHARE_CHECK_INTERVAL").MustDuration(5 * time.Minute); AnorakDocs.ShareCheckInterval <= 0 {
		return fmt.Errorf("[anorak.docs] SHARE_CHECK_INTERVAL must be a positive duration such as 5m, found %q", sec.Key("SHARE_CHECK_INTERVAL").String())
	}
	if AnorakDocs.ShareMaxFiles, err = anorakDocsCount(sec, "SHARE_MAX_FILES", 100*1000, 10*1000*1000); err != nil {
		return err
	} else if AnorakDocs.ShareMaxFiles == 0 {
		return fmt.Errorf("[anorak.docs] SHARE_MAX_FILES must be a number from 1 to 10000000, found %q", sec.Key("SHARE_MAX_FILES").String())
	}
	AnorakDocs.IndexerPath = filepath.ToSlash(sec.Key("INDEXER_PATH").MustString(filepath.ToSlash(filepath.Join(AppDataPath, "indexers/anorak_docs.bleve"))))
	if !filepath.IsAbs(AnorakDocs.IndexerPath) {
		AnorakDocs.IndexerPath = filepath.ToSlash(filepath.Join(AppWorkPath, AnorakDocs.IndexerPath))
	}
	checkOverlappedPath("[anorak.docs].INDEXER_PATH", AnorakDocs.IndexerPath)
	if AnorakDocs.MaxTextSize, err = anorakDocsBytes(sec, "MAX_TEXT_SIZE", 8*1024*1024, false); err != nil {
		return err
	}
	if AnorakDocs.ExtractTimeout = sec.Key("EXTRACT_TIMEOUT").MustDuration(2 * time.Minute); AnorakDocs.ExtractTimeout <= 0 {
		return fmt.Errorf("[anorak.docs] EXTRACT_TIMEOUT must be a positive duration such as 2m, found %q", sec.Key("EXTRACT_TIMEOUT").String())
	}
	if AnorakDocs.MaxSourcePages, err = anorakDocsCount(sec, "MAX_SOURCE_PAGES", 5000, 100*1000); err != nil {
		return err
	}
	if AnorakDocs.MaxSources, err = anorakDocsCount(sec, "MAX_SOURCES", 20, 1000); err != nil {
		return err
	}
	AnorakDocs.Storage, err = getStorage(rootCfg, "anorak_docs", "", nil)
	return err
}

// anorakDocsCount reads a count from 0 to most.
func anorakDocsCount(sec ConfigSection, key string, def, most int) (int, error) {
	value := strings.TrimSpace(sec.Key(key).String())
	if value == "" {
		return def, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > most {
		return 0, fmt.Errorf("[anorak.docs] %s must be a number from 0 to %d, found %q", key, most, value)
	}
	return n, nil
}

// anorakDocsBytes reads a size such as "100 MiB", failing startup on a value it can't read rather than lifting the limit.
func anorakDocsBytes(sec ConfigSection, key string, def int64, noLimit bool) (int64, error) {
	value := strings.TrimSpace(sec.Key(key).String())
	switch {
	case value == "":
		return def, nil
	case value == "-1" && noLimit:
		return -1, nil
	}
	n, err := util.ParseByteSize(value)
	if err != nil || n == 0 || n > math.MaxInt64 {
		return 0, fmt.Errorf("[anorak.docs] %s must be a positive size such as 100 MiB%s, found %q", key, util.Iif(noLimit, " or -1", ""), value)
	}
	return int64(n), nil
}
