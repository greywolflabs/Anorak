// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import (
	"cmp"
	"slices"
	"strings"
)

// DetectFromSound is the language setting that has the speech server work the language out from the sound, which
// whisper.cpp does in a second pass on every call. Empty uses each person's browser language.
const DetectFromSound = "auto"

// browserAliases are browser language codes Whisper knows by another code.
var browserAliases = map[string]string{"nb": "no", "iw": "he", "fil": "tl", "jv": "jw"}

// Language is one Whisper knows: its code, as speech servers take it, and its English name.
type Language struct{ Code, Name string }

// Languages are Whisper's, in its own order, which puts the most heard first.
var Languages = []Language{
	{"en", "English"},
	{"zh", "Chinese"},
	{"de", "German"},
	{"es", "Spanish"},
	{"ru", "Russian"},
	{"ko", "Korean"},
	{"fr", "French"},
	{"ja", "Japanese"},
	{"pt", "Portuguese"},
	{"tr", "Turkish"},
	{"pl", "Polish"},
	{"ca", "Catalan"},
	{"nl", "Dutch"},
	{"ar", "Arabic"},
	{"sv", "Swedish"},
	{"it", "Italian"},
	{"id", "Indonesian"},
	{"hi", "Hindi"},
	{"fi", "Finnish"},
	{"vi", "Vietnamese"},
	{"he", "Hebrew"},
	{"uk", "Ukrainian"},
	{"el", "Greek"},
	{"ms", "Malay"},
	{"cs", "Czech"},
	{"ro", "Romanian"},
	{"da", "Danish"},
	{"hu", "Hungarian"},
	{"ta", "Tamil"},
	{"no", "Norwegian"},
	{"th", "Thai"},
	{"ur", "Urdu"},
	{"hr", "Croatian"},
	{"bg", "Bulgarian"},
	{"lt", "Lithuanian"},
	{"la", "Latin"},
	{"mi", "Maori"},
	{"ml", "Malayalam"},
	{"cy", "Welsh"},
	{"sk", "Slovak"},
	{"te", "Telugu"},
	{"fa", "Persian"},
	{"lv", "Latvian"},
	{"bn", "Bengali"},
	{"sr", "Serbian"},
	{"az", "Azerbaijani"},
	{"sl", "Slovenian"},
	{"kn", "Kannada"},
	{"et", "Estonian"},
	{"mk", "Macedonian"},
	{"br", "Breton"},
	{"eu", "Basque"},
	{"is", "Icelandic"},
	{"hy", "Armenian"},
	{"ne", "Nepali"},
	{"mn", "Mongolian"},
	{"bs", "Bosnian"},
	{"kk", "Kazakh"},
	{"sq", "Albanian"},
	{"sw", "Swahili"},
	{"gl", "Galician"},
	{"mr", "Marathi"},
	{"pa", "Punjabi"},
	{"si", "Sinhala"},
	{"km", "Khmer"},
	{"sn", "Shona"},
	{"yo", "Yoruba"},
	{"so", "Somali"},
	{"af", "Afrikaans"},
	{"oc", "Occitan"},
	{"ka", "Georgian"},
	{"be", "Belarusian"},
	{"tg", "Tajik"},
	{"sd", "Sindhi"},
	{"gu", "Gujarati"},
	{"am", "Amharic"},
	{"yi", "Yiddish"},
	{"lo", "Lao"},
	{"uz", "Uzbek"},
	{"fo", "Faroese"},
	{"ht", "Haitian Creole"},
	{"ps", "Pashto"},
	{"tk", "Turkmen"},
	{"nn", "Nynorsk"},
	{"mt", "Maltese"},
	{"sa", "Sanskrit"},
	{"lb", "Luxembourgish"},
	{"my", "Myanmar"},
	{"bo", "Tibetan"},
	{"tl", "Tagalog"},
	{"mg", "Malagasy"},
	{"as", "Assamese"},
	{"tt", "Tatar"},
	{"haw", "Hawaiian"},
	{"ln", "Lingala"},
	{"ha", "Hausa"},
	{"ba", "Bashkir"},
	{"jw", "Javanese"},
	{"su", "Sundanese"},
	{"yue", "Cantonese"},
}

// KnownLanguage reports whether code is one of Languages, DetectFromSound, or empty for the browser's language.
func KnownLanguage(code string) bool {
	return code == "" || code == DetectFromSound || slices.ContainsFunc(Languages, func(l Language) bool { return l.Code == code })
}

// BrowserLanguage is the Whisper code for a browser's language tag such as pt-BR, empty when Whisper doesn't know it.
func BrowserLanguage(tag string) string {
	code, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	if code = cmp.Or(browserAliases[code], code); code == "" || code == DetectFromSound || !KnownLanguage(code) {
		return ""
	}
	return code
}
