// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"path/filepath"
	"testing"
	"time"

	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadAnorakDocsFrom(t *testing.T) {
	defer test.MockVariableValue(&AnorakDocs)()
	defer test.MockVariableValue(&AppDataPath, "/appdata")()
	load := func(ini string) error {
		cfg, err := NewConfigProviderFromData(ini)
		require.NoError(t, err)
		return loadAnorakDocsFrom(cfg)
	}

	require.NoError(t, load(""))
	assert.EqualValues(t, 1024*1024*1024, AnorakDocs.MaxFileSize)
	assert.EqualValues(t, 10*1024*1024*1024, AnorakDocs.MaxDocsSize)
	assert.EqualValues(t, 1024*1024*1024, AnorakDocs.MaxArtifactsSize)
	assert.EqualValues(t, 10*1024*1024*1024, AnorakDocs.MaxPersonalSize)
	assert.Equal(t, 10, AnorakDocs.MaxRevisions)
	assert.Equal(t, 30, AnorakDocs.BinDays)
	assert.Empty(t, AnorakDocs.AllowedTypes, "the Drive takes any file")
	assert.True(t, AnorakDocs.WebDAV)
	assert.Equal(t, LocalStorageType, AnorakDocs.Storage.Type)
	assert.Equal(t, filepath.Clean("/appdata/anorak_docs"), filepath.Clean(AnorakDocs.Storage.Path))
	assert.Equal(t, filepath.Clean("/appdata/indexers/anorak_docs.bleve"), filepath.Clean(AnorakDocs.IndexerPath))
	assert.EqualValues(t, 8*1024*1024, AnorakDocs.MaxTextSize)
	assert.Equal(t, 2*time.Minute, AnorakDocs.ExtractTimeout)
	assert.Equal(t, 5000, AnorakDocs.MaxSourcePages)
	assert.Equal(t, 20, AnorakDocs.MaxSources)
	assert.True(t, AnorakDocs.OutsideSourcesOn())

	require.NoError(t, load("[anorak.docs]\nMAX_FILE_SIZE = 5 MiB\nMAX_DOCS_SIZE = -1\nMAX_PERSONAL_SIZE = 0\nMAX_REVISIONS = 0\nALLOWED_TYPES = text/plain, Text/Markdown\nWEBDAV = false\n[storage.anorak_docs]\nSTORAGE_TYPE = minio\n"))
	assert.EqualValues(t, 5*1024*1024, AnorakDocs.MaxFileSize)
	assert.EqualValues(t, -1, AnorakDocs.MaxDocsSize)
	assert.Zero(t, AnorakDocs.MaxPersonalSize)
	assert.Equal(t, []string{"text/plain", "text/markdown"}, AnorakDocs.AllowedTypes)
	assert.Equal(t, 0, AnorakDocs.MaxRevisions)
	assert.False(t, AnorakDocs.WebDAV)
	assert.Equal(t, MinioStorageType, AnorakDocs.Storage.Type)
	require.NoError(t, load("[anorak.docs]\nMAX_SOURCE_PAGES = 0\n"))
	assert.False(t, AnorakDocs.OutsideSourcesOn())

	for _, ini := range []string{"MAX_FILE_SIZE = -1", "MAX_FILE_SIZE = lots", "MAX_ARTIFACTS_SIZE = 0", "MAX_REVISIONS = -2", "MAX_REVISIONS = ten", "MAX_TEXT_SIZE = 0", "EXTRACT_TIMEOUT = -1s", "MAX_SOURCE_PAGES = -1", "MAX_SOURCES = many", "BIN_DAYS = 0", "BIN_DAYS = 4000"} {
		assert.Error(t, load("[anorak.docs]\n"+ini+"\n"), ini)
	}
}
