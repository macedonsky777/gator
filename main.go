package main

import (
	"context"
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/macedonsky777/gator/internal/config"
	"github.com/macedonsky777/gator/internal/database"
)

type authedHandler func(s *config.State, cmd config.Command, user database.User) error

func middlewareLoggedIn(handler authedHandler) func(*config.State, config.Command) error {
	return func(s *config.State, cmd config.Command) error {
		username := s.Cfg.CurrentUser
		if username == "" {
			return errors.New("you must be logged in to do that")
		}
		user, err := s.DB.GetUser(context.Background(), username)
		if err != nil {
			return fmt.Errorf("couldn't find logged in user: %w", err)
		}
		return handler(s, cmd, user)
	}
}

func handlerLogin(c *config.State, cmd config.Command) error {
	if len(cmd.Args) < 1 {
		return errors.New("username required")
	}
	name := cmd.Args[0]
	_, err := c.DB.GetUser(context.Background(), name)
	if err != nil {
		return fmt.Errorf("user not found: %w", err)
	}

	err = c.Cfg.SetUser(name)
	if err != nil {
		return fmt.Errorf("Username was not set, %w", err)
	}
	fmt.Printf("current user set to %s\n", name)
	return nil
}

func handlerRegister(s *config.State, cmd config.Command) error {
	if len(cmd.Args) < 1 {
		return errors.New("username is required")
	}
	name := cmd.Args[0]
	now := time.Now()

	user, err := s.DB.CreateUser(context.Background(), database.CreateUserParams{
		ID:        uuid.New(),
		CreatedAt: now,
		UpdatedAt: now,
		Name:      name,
	})
	if err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}
	if err := s.Cfg.SetUser(user.Name); err != nil {
		return fmt.Errorf("user created, but failed to set as current: %w", err)
	}

	fmt.Printf("User '%s' created and logged in.\n", user.Name)
	err = s.Cfg.SetUser(name)
	return nil
}

func handlerReset(s *config.State, cmd config.Command) error {
	err := s.DB.DeleteAllUsers(context.Background())
	if err != nil {
		return fmt.Errorf("failed to drop users: %w", err)
	}
	if err := s.Cfg.SetUser(""); err != nil {
		return fmt.Errorf("Failed to reset current user: %w", err)
	}
	fmt.Println("All users deleted")
	return nil
}

func hendlerUsers(s *config.State, cmd config.Command) error {
	users, err := s.DB.GetUsers(context.Background())
	if err != nil {
		return fmt.Errorf("failed to get users: %w", err)
	}

	for _, user := range users {
		line := "* " + user.Name
		if user.Name == s.Cfg.CurrentUser {
			line += " (current)"
		}
		fmt.Println(line)
	}
	return nil
}

func handlerAgg(s *config.State, cmd config.Command) error {
	if len(cmd.Args) < 1 {
		return errors.New("usage: agg <time_between_rewuests>")
	}
	duration, err := time.ParseDuration(cmd.Args[0])
	if err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}

	log.Printf("Collecting feeds every %v", duration)
	scrapeFeeds(s)
	ticker := time.NewTicker(duration)
	for range ticker.C {
		scrapeFeeds(s)
	}
	return nil
}

func fetchFeed(ctx context.Context, feedURL string) (*config.RSSFeed, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("User-Agent", "gator")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bad status: %s", resp.Status)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	var feed config.RSSFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, fmt.Errorf("unmarshal: %w", err)
	}

	feed.Channel.Title = html.UnescapeString(feed.Channel.Title)
	feed.Channel.Description = html.UnescapeString(feed.Channel.Description)
	for i := range feed.Channel.Items {
		feed.Channel.Items[i].Title = html.UnescapeString(feed.Channel.Items[i].Title)
		feed.Channel.Items[i].Description = html.UnescapeString(feed.Channel.Items[i].Description)
	}

	return &feed, nil
}

func handlerAddFeed(s *config.State, cmd config.Command, user database.User) error {
	if len(cmd.Args) < 2 {
		return errors.New("usage: addfeed <name> <url>")
	}

	name := cmd.Args[0]
	url := cmd.Args[1]

	now := time.Now()
	feed, err := s.DB.CreateFeed(context.Background(), database.CreateFeedParams{
		ID:        uuid.New(),
		CreatedAt: now,
		UpdatedAt: now,
		Name:      name,
		Url:       url,
		UserID:    uuid.NullUUID{user.ID, true},
	})
	if err != nil {
		return fmt.Errorf("failed to create feed: %w", err)
	}
	_, err = s.DB.CreateFeedFollow(context.Background(), database.CreateFeedFollowParams{
		ID:        uuid.New(),
		CreatedAt: now,
		UpdatedAt: now,
		UserID:    uuid.NullUUID{user.ID, true},
		FeedID:    uuid.NullUUID{feed.ID, true},
	})
	if err != nil {
		return fmt.Errorf("failed to create feed follow: %w", err)
	}
	fmt.Printf("Feed created:\n- Name: %s\n- URL: %s\n", feed.Name, feed.Url)
	return nil
}

func handlerListFeeds(s *config.State, cmd config.Command) error {
	ctx := context.Background()

	feeds, err := s.DB.ListFeedsWithUsers(ctx)
	if err != nil {
		return fmt.Errorf("could not list feeds: %w", err)
	}

	for _, f := range feeds {
		fmt.Printf("Feed: %s\n", f.FeedName)
		fmt.Printf("URL: %s\n", f.Url)
		fmt.Printf("User: %s\n", f.UserName)
		fmt.Println("---")
	}

	return nil
}

func handlerFollow(s *config.State, cmd config.Command) error {
	if len(cmd.Args) < 1 {
		return errors.New("give a link ass arg")
	}
	url := cmd.Args[0]

	username := s.Cfg.CurrentUser
	if username == "" {
		return errors.New("no user logged in")
	}

	user, err := s.DB.GetUser(context.Background(), username)
	if err != nil {
		return fmt.Errorf("failed to get current user: %w", err)
	}

	feed, err := s.DB.GetFeedByUrl(context.Background(), url)
	if err != nil {
		return fmt.Errorf("feed not found at url %s: %w", url, err)
	}

	now := time.Now()
	feedFollow, err := s.DB.CreateFeedFollow(context.Background(), database.CreateFeedFollowParams{
		ID:        uuid.New(),
		CreatedAt: now,
		UpdatedAt: now,
		UserID:    uuid.NullUUID{user.ID, true},
		FeedID:    uuid.NullUUID{feed.ID, true},
	})
	if err != nil {
		return fmt.Errorf("failed to follow feed: %w", err)
	}
	fmt.Printf("User '%s' is now following feed '%s'.\n", feedFollow.UserName, feedFollow.FeedName)
	return nil
}

func handlerUnfollow(s *config.State, cmd config.Command, user database.User) error {
	if len(cmd.Args) < 1 {
		return errors.New("usage: unfollow <feed_url>")
	}
	url := cmd.Args[0]

	feed, err := s.DB.GetFeedByUrl(context.Background(), url)
	if err != nil {
		return fmt.Errorf("could not find feed by url: %w", err)
	}

	err = s.DB.DeleteFeedFollow(context.Background(), database.DeleteFeedFollowParams{
		UserID: uuid.NullUUID{user.ID, true},
		FeedID: uuid.NullUUID{feed.ID, true},
	})
	if err != nil {
		return fmt.Errorf("could not unfollow feed: %w", err)
	}

	fmt.Printf("Unfollowed %s\n", feed.Name)
	return nil
}

func handleBrowse(s *config.State, cmd config.Command, user database.User) error {
	limit := int32(2)
	if len(cmd.Args) > 0 {
		limitInt, err := strconv.Atoi(cmd.Args[0])
		if err != nil {
			return fmt.Errorf("invalid limit: %w", err)
		}
		limit = int32(limitInt)
	}
	posts, err := s.DB.GetPostsForUser(context.Background(), database.GetPostsForUserParams{
		UserID: uuid.NullUUID{user.ID, true},
		Limit:  limit,
	})
	if err != nil {
		return fmt.Errorf("couldn't get posts for user: %w", err)
	}

	if len(posts) == 0 {
		fmt.Println("No posts found for the feeds you're following.")
		return nil
	}

	fmt.Printf("--- Last %d posts ---\n", limit)
	for _, post := range posts {
		fmt.Printf("Title: %s\n", post.Title)
		fmt.Printf("URL: %s\n", post.Url)
		if post.Description.Valid {
			fmt.Printf("Description: %s\n", post.Description.String)
		}
		fmt.Printf("Published: %s\n", post.PublishedAt.Format(time.RFC822))
		fmt.Println("______________")
	}
	return nil
}

func scrapeFeeds(s *config.State) {
	feed, err := s.DB.GetNextFeedToFetch(context.Background())
	if err != nil {
		if err == sql.ErrNoRows {
			log.Println("no feeds to fetch")
			return
		}
		log.Printf("error getting next feed to fetch: %v\n", err)
		return
	}

	log.Printf("fetching %s...", feed.Url)
	rssFeed, err := fetchFeed(context.Background(), feed.Url)
	if err != nil {
		log.Printf("error fetching feed %s: %v\n", feed.Url, err)
		return
	}

	for _, item := range rssFeed.Channel.Items {
		pubTime, err := time.Parse(time.RFC1123Z, item.PubDate)
		if err != nil {
			// Спробуємо інший поширений формат, якщо перший не спрацював
			pubTime, err = time.Parse(time.RFC1123, item.PubDate)
			if err != nil {
				log.Printf("couldn't parse date '%s' for post '%s': %v", item.PubDate, item.Title, err)
				continue
			}
		}

		var description sql.NullString
		if item.Description != "" {
			description.String = item.Description
			description.Valid = true
		}

		_, err = s.DB.CreatePost(context.Background(), database.CreatePostParams{
			ID:          uuid.New(),
			CreatedAt:   time.Now().UTC(),
			UpdatedAt:   time.Now().UTC(),
			Title:       item.Title,
			Url:         item.Link,
			Description: description,
			PublishedAt: pubTime,
			FeedID:      feed.ID,
		})
		if err != nil {
			if pqErr, ok := err.(*pq.Error); ok {
				if pqErr.Code == "23505" {
					continue
				}
			}
			log.Printf("failed to create post '%s': %v\n", item.Title, err)
		}
	}

	_, err = s.DB.MarkFeedFetched(context.Background(), feed.ID)
	if err != nil {
		log.Printf("error marking feed %s as fetched: %v\n", feed.Url, err)
		return
	}
}

func handlerFollowing(s *config.State, cmd config.Command) error {
	username := s.Cfg.CurrentUser
	if username == "" {
		return errors.New(" no user logged in")
	}

	user, err := s.DB.GetUser(context.Background(), username)
	if err != nil {
		return fmt.Errorf("failed to get current user: %w", err)
	}

	feedFollows, err := s.DB.GetFeedFollowsForUser(context.Background(), uuid.NullUUID{UUID: user.ID, Valid: true})
	if err != nil {
		return fmt.Errorf("failed to get feed follows for user: %w", err)
	}

	if len(feedFollows) == 0 {
		fmt.Println("No feeds found")
		return nil
	}
	fmt.Println("Feeds you are following:")
	for _, f := range feedFollows {
		fmt.Printf("- %s\n", f.FeedName)
	}
	return nil
}

func main() {
	cfg, err := config.Read()
	if err != nil {
		log.Fatalf("error reading config: %v\n", err)
	}
	s := config.State{Cfg: &cfg}

	db, err := sql.Open("postgres", s.Cfg.DBUrl)
	if err != nil {
		log.Fatal(err)
	}

	dbQueries := database.New(db)

	s = config.State{
		Cfg: &cfg,
		DB:  dbQueries,
	}
	cmds := config.Commands{
		Handlers: make(map[string]func(*config.State, config.Command) error),
	}

	cmds.Register("register", handlerRegister)
	cmds.Register("reset", handlerReset)
	cmds.Register("login", handlerLogin)
	cmds.Register("users", hendlerUsers)
	cmds.Register("agg", handlerAgg)
	cmds.Register("addfeed", middlewareLoggedIn(handlerAddFeed))
	cmds.Register("feeds", handlerListFeeds)
	cmds.Register("follow", handlerFollow)
	cmds.Register("following", handlerFollowing)
	cmds.Register("unfollow", middlewareLoggedIn(handlerUnfollow))
	cmds.Register("browse", middlewareLoggedIn(handleBrowse))
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "not enough arguments")
		os.Exit(1)
	}

	cmdName := os.Args[1]
	cmdArgs := os.Args[2:]

	cmd := config.Command{
		Name: cmdName,
		Args: cmdArgs,
	}

	if err = cmds.Run(&s, cmd); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
