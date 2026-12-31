package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/settings"
)

func (s *Server) siteRoutes(router gin.IRoutes) {
	router.GET("/v1/site", s.handle(showSite))
}

type siteBanner struct {
	Text string  `json:"text"`
	Link *string `json:"link"`
	Tone string  `json:"tone"`
}

type siteFeatures struct {
	SignUps     bool `json:"sign_ups"`
	Shouts      bool `json:"shouts"`
	Playlists   bool `json:"playlists"`
	Imports     bool `json:"imports"`
	Connections bool `json:"connections"`
	Pictures    bool `json:"pictures"`
	Apps        bool `json:"apps"`
}

type siteLimits struct {
	ShoutLength     uint32 `json:"shout_length"`
	AboutLength     uint32 `json:"about_length"`
	PlaylistTracks  uint32 `json:"playlist_tracks"`
	PlaylistMembers uint32 `json:"playlist_members"`
	PictureBytes    uint32 `json:"picture_bytes"`
}

type siteJSON struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	HomeTitle   string       `json:"home_title"`
	HomeText    string       `json:"home_text"`
	FooterText  string       `json:"footer_text"`
	Address     string       `json:"address"`
	Accent      string       `json:"accent"`
	Banner      *siteBanner  `json:"banner"`
	Features    siteFeatures `json:"features"`
	Limits      siteLimits   `json:"limits"`
}

// showSite answers with what a website needs to know about this server before anyone signs in.
func showSite(r *Request) error {
	values := r.App.Values()
	texts, err := settings.Texts(r.Ctx, r.App.Lookups())
	if err != nil {
		return err
	}
	var banner *siteBanner
	if texts["banner_text"] != "" {
		banner = &siteBanner{Text: texts["banner_text"], Tone: texts["banner_tone"]}
		if link := texts["banner_link"]; link != "" {
			banner.Link = &link
		}
	}
	return r.JSON(http.StatusOK, siteJSON{
		Name:        texts["site_name"],
		Description: texts["site_description"],
		HomeTitle:   texts["home_title"],
		HomeText:    texts["home_text"],
		FooterText:  texts["footer_text"],
		Address:     texts["site_address"],
		Accent:      texts["accent"],
		Banner:      banner,
		Features: siteFeatures{
			SignUps:     values.SignUps,
			Shouts:      values.Shouts,
			Playlists:   values.Playlists,
			Imports:     values.Imports,
			Connections: values.Connections,
			Pictures:    values.Pictures,
			Apps:        values.Apps,
		},
		Limits: siteLimits{
			ShoutLength:     values.ShoutLength,
			AboutLength:     values.AboutLength,
			PlaylistTracks:  values.PlaylistTracks,
			PlaylistMembers: values.PlaylistMembers,
			PictureBytes:    values.PictureBytes,
		},
	})
}
