// Copyright 2023 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"strings"
	"sync"

	"gitea.dev/modules/log"
	"gitea.dev/modules/setting/config"
)

type PictureStruct struct {
	DisableGravatar       *config.Option[bool]
	EnableFederatedAvatar *config.Option[bool]
}

type OpenWithEditorApp struct {
	DisplayName string
	OpenURL     string
}

type OpenWithEditorAppsType []OpenWithEditorApp

// ToTextareaString is only used in templates, for help prompt only
// TODO: OPEN-WITH-EDITOR-APP-JSON: Because there is no "rich UI", a plain text editor is used to manage the list of apps
// Maybe we can use some better formats like Yaml in the future, then a simple textarea can manage the config clearly
func (t OpenWithEditorAppsType) ToTextareaString() string {
	var ret strings.Builder
	for _, app := range t {
		ret.WriteString(app.DisplayName + " = " + app.OpenURL + "\n")
	}
	return ret.String()
}

func openWithEditorAppsDefaultValue() OpenWithEditorAppsType {
	return OpenWithEditorAppsType{
		{
			DisplayName: "VS Code",
			OpenURL:     "vscode://vscode.git/clone?url={url}",
		},
		{
			DisplayName: "VSCodium",
			OpenURL:     "vscodium://vscode.git/clone?url={url}",
		},
		{
			DisplayName: "Intellij IDEA",
			OpenURL:     "jetbrains://idea/checkout/git?idea.required.plugins.id=Git4Idea&checkout.repo={url}",
		},
	}
}

type RepositoryStruct struct {
	OpenWithEditorApps *config.Option[OpenWithEditorAppsType]
	GitGuideRemoteName *config.Option[string]
}

// AnorakDriveStruct is the site's Drive limits set in Site Administration, 0 (unset) taking [anorak.docs]'s, and its
// switches for Drives on shares.
type AnorakDriveStruct struct {
	MaxFileSize     *config.Option[int64]
	MaxDocsSize     *config.Option[int64]
	MaxPersonalSize *config.Option[int64]
	SharesSMB       *config.Option[bool] // new Drives may connect a Samba share
	SharesFolder    *config.Option[bool] // site admins may connect a Drive to a folder on the server
}

type ConfigStruct struct {
	Picture     *PictureStruct
	Repository  *RepositoryStruct
	Instance    *InstanceStruct
	AnorakDrive *AnorakDriveStruct
}

var (
	defaultConfig     *ConfigStruct
	defaultConfigOnce sync.Once
)

func initDefaultConfig() {
	config.SetCfgSecKeyGetter(&cfgSecKeyGetter{})
	defaultConfig = &ConfigStruct{
		Picture: &PictureStruct{
			DisableGravatar:       config.NewOption[bool]("picture.disable_gravatar").WithDefaultSimple(true).WithFileConfig(config.CfgSecKey{Sec: "picture", Key: "DISABLE_GRAVATAR"}),
			EnableFederatedAvatar: config.NewOption[bool]("picture.enable_federated_avatar").WithFileConfig(config.CfgSecKey{Sec: "picture", Key: "ENABLE_FEDERATED_AVATAR"}),
		},
		Repository: &RepositoryStruct{
			OpenWithEditorApps: config.NewOption[OpenWithEditorAppsType]("repository.open-with.editor-apps").WithEmptyAsDefault().WithDefaultFunc(openWithEditorAppsDefaultValue),
			GitGuideRemoteName: config.NewOption[string]("repository.git-guide-remote-name").WithEmptyAsDefault().WithDefaultSimple("origin"),
		},
		Instance: &InstanceStruct{
			WebBanner:       config.NewOption[WebBannerType]("instance.web_banner"),
			MaintenanceMode: config.NewOption[MaintenanceModeType]("instance.maintenance_mode"),
		},
		AnorakDrive: &AnorakDriveStruct{
			MaxFileSize:     config.NewOption[int64]("anorak_drive.max_file_size").WithDefaultFunc(func() int64 { return AnorakDocs.MaxFileSize }).WithEmptyAsDefault(),
			MaxDocsSize:     config.NewOption[int64]("anorak_drive.max_docs_size").WithDefaultFunc(func() int64 { return AnorakDocs.MaxDocsSize }).WithEmptyAsDefault(),
			MaxPersonalSize: config.NewOption[int64]("anorak_drive.max_personal_size").WithDefaultFunc(func() int64 { return AnorakDocs.MaxPersonalSize }).WithEmptyAsDefault(),
			SharesSMB:       config.NewOption[bool]("anorak_drive.shares_smb").WithDefaultSimple(true),
			SharesFolder:    config.NewOption[bool]("anorak_drive.shares_folder").WithDefaultSimple(true),
		},
	}
}

func Config() *ConfigStruct {
	defaultConfigOnce.Do(initDefaultConfig)
	return defaultConfig
}

type cfgSecKeyGetter struct{}

func (c cfgSecKeyGetter) GetValue(sec, key string) (v string, has bool) {
	if key == "" {
		return "", false
	}
	cfgSec, err := CfgProvider.GetSection(sec)
	if err != nil {
		log.Error("Unable to get config section: %q", sec)
		return "", false
	}
	cfgKey := ConfigSectionKey(cfgSec, key)
	if cfgKey == nil {
		return "", false
	}
	return cfgKey.Value(), true
}
