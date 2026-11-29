package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/eric/callit-backend/internal/adapter/ai"
	"github.com/eric/callit-backend/internal/adapter/fossapay"
	"github.com/eric/callit-backend/internal/adapter/handler"
	authmw "github.com/eric/callit-backend/internal/adapter/handler/middleware"
	"github.com/eric/callit-backend/internal/adapter/handler/respond"
	"github.com/eric/callit-backend/internal/adapter/mailer"
	"github.com/eric/callit-backend/internal/adapter/nearintents"
	"github.com/eric/callit-backend/internal/adapter/panta"
	"github.com/eric/callit-backend/internal/adapter/repository"
	"github.com/eric/callit-backend/internal/adapter/solanapay"
	"github.com/eric/callit-backend/internal/adapter/stellar"
	"github.com/eric/callit-backend/internal/config"
	"github.com/eric/callit-backend/internal/core/ports"
	"github.com/eric/callit-backend/internal/service"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg := config.Load()

	e := echo.New()
	e.HideBanner = true
	e.HTTPErrorHandler = respond.GlobalErrorHandler
	e.Use(middleware.Recover())
	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete},
		AllowHeaders: []string{"Content-Type", "Authorization"},
	}))

	// ── Database ─────────────────────────────────────────────────────────
	dbPool, err := repository.NewPostgresDB(context.Background(), cfg.DatabaseURL)
	if err != nil {
		logger.Error("DB connection failed", "error", err)
		os.Exit(1)
	}
	defer dbPool.Close()
	logger.Info("Database connected")

	// ── Repositories ─────────────────────────────────────────────────────
	userRepo := repository.NewUserRepository(dbPool)
	communityRepo := repository.NewCommunityRepository(dbPool)
	createSessionRepo := repository.NewCreateSessionRepository(dbPool)
	marketMetaRepo := repository.NewMarketMetaRepository(dbPool)
	fundingRepo := repository.NewFundingRepository(dbPool)

	// ── Email (real Resend if configured, else logs the code) ──────────
	var emailService = mailer.NewMockEmailService(logger)
	if cfg.ResendAPIKey != "" {
		emailService = mailer.NewResendEmailService(cfg.ResendAPIKey, cfg.ResendSenderEmail, cfg.ResendSenderName, logger)
		logger.Info("Resend email service active")
	} else {
		logger.Warn("Mock email service active — set RESEND_API_KEY for production")
	}

	// ── Panta client (real if PANTA_MOCK=false, else in-memory fixtures) ─
	pantaClient := panta.NewMockClient()
	if !cfg.PantaMock {
		pantaClient = panta.NewRealClient(cfg.PantaAPIBase, cfg.PantaAPIKey)
		logger.Info("Panta client: live", "base", cfg.PantaAPIBase)
	} else {
		logger.Warn("Panta client: MOCK — set PANTA_MOCK=false with a real PANTA_API_KEY for production")
	}

	// ── FossaPay client (real if !cfg.FossapayMock && cfg.FossapayAPIKey != "", else mock) ─
	var fossapayClient ports.FossapayClient = fossapay.NewMockClient()
	if !cfg.FossapayMock && cfg.FossapayAPIKey != "" {
		fossapayClient = fossapay.NewRealClient(cfg.FossapayAPIBase, cfg.FossapayAPIKey)
		logger.Info("FossaPay client: live", "base", cfg.FossapayAPIBase)
	} else {
		logger.Warn("FossaPay client: MOCK — set FOSSAPAY_API_KEY for production")
	}

	// ── AI compiler (Groq if GROQ_API_KEY set, Anthropic if ANTHROPIC_API_KEY set, else Mock) ─
	compiler := ai.NewMockCompiler()
	if !cfg.AIMock && cfg.GroqAPIKey != "" {
		compiler = ai.NewGroqCompiler(cfg.GroqAPIKey, cfg.GroqModel)
		logger.Info("AI compiler: live Groq", "model", cfg.GroqModel)
	} else if !cfg.AIMock && cfg.AnthropicAPIKey != "" {
		compiler = ai.NewAnthropicCompiler(cfg.AnthropicAPIKey, cfg.AnthropicModel)
		logger.Info("AI compiler: live Anthropic", "model", cfg.AnthropicModel)
	} else {
		logger.Warn("AI compiler: MOCK — set GROQ_API_KEY (or ANTHROPIC_API_KEY) with AI_MOCK=false for production")
	}

	// ── Services ─────────────────────────────────────────────────────────
	authSvc := service.NewAuthService(userRepo, emailService)
	communitySvc := service.NewCommunityService(communityRepo, marketMetaRepo, pantaClient)
	marketCreateSvc := service.NewMarketCreateService(pantaClient, compiler, createSessionRepo, marketMetaRepo, communityRepo)
	orderSvc := service.NewOrderService(pantaClient, communitySvc)
	shareCardSvc := service.NewShareCardService(pantaClient, marketMetaRepo, cfg.StaticDir, cfg.PublicURL)
	fundingSvc := service.NewFundingService(fundingRepo, userRepo, fossapayClient, cfg.FossapayWebhookSecret, logger)
	if cfg.TreasurySecretKey != "" {
		treasury, err := solanapay.NewTreasury(cfg.TreasurySecretKey, cfg.SolanaRPCURL)
		if err != nil {
			logger.Error("treasury disabled: bad TREASURY_SECRET_KEY", "err", err)
		} else {
			fundingSvc.SetPayer(treasury, cfg.PayoutMaxUSDC)
			logger.Info("USDC payouts: on", "treasury", treasury.Address(), "maxUSDC", cfg.PayoutMaxUSDC)
			go func() {
				bctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				sol, usdc, err := treasury.Balances(bctx)
				if err != nil {
					logger.Error("treasury balance check failed", "err", err)
					return
				}
				logger.Info("treasury balance", "sol", sol, "usdc", usdc, "address", treasury.Address())
			}()
		}
	} else {
		logger.Warn("USDC payouts: off, set TREASURY_SECRET_KEY to send USDC after a naira payment")
	}
	fundingSvc.StartReconciler(context.Background(), 20*time.Second)

	// ── NEAR Intents & AI Truth Synthesis (NEAR Hackathon) ──────────────
	nearIntentsClient := nearintents.NewRealClient("")
	nearIntentsSvc := service.NewNearIntentsService(nearIntentsClient, userRepo, logger)
	truthSynthesisSvc := service.NewTruthSynthesisService(pantaClient)

	// ── Handlers ─────────────────────────────────────────────────────────
	authH := handler.NewAuthHandler(authSvc, cfg.JWTSecret)
	marketsH := handler.NewMarketsHandler(pantaClient)
	marketCreateH := handler.NewMarketCreateHandler(marketCreateSvc, pantaClient)
	orderH := handler.NewOrderHandler(orderSvc)
	positionsH := handler.NewPositionsHandler(pantaClient)
	claimsH := handler.NewClaimsHandler(pantaClient)
	tradesH := handler.NewTradesHandler(pantaClient, communitySvc)
	communityH := handler.NewCommunityHandler(communitySvc)
	shareCardH := handler.NewShareCardHandler(shareCardSvc)
	meH := handler.NewMeHandler(marketMetaRepo, pantaClient)
	fundingH := handler.NewFundingHandler(fundingSvc)
	nearIntentsH := handler.NewNearIntentsHandler(nearIntentsSvc)
	truthSynthesisH := handler.NewTruthSynthesisHandler(truthSynthesisSvc)
	walletBalanceH := handler.NewWalletBalanceHandler()

	stellarClient := stellar.NewClient(stellar.DefaultTestnetConfig())
	stellarH := handler.NewStellarHandler(stellarClient)

	// Live showcase arena: real testnet wallets and sponsored bets.
	arenaH := handler.NewStellarArenaHandler(nil, nil)
	if as, ss := os.Getenv("STELLAR_ADMIN_SECRET"), os.Getenv("STELLAR_SPONSOR_SECRET"); as != "" && ss != "" {
		market := os.Getenv("STELLAR_ARENA_MARKET")
		if market == "" {
			market = "lagos_showcase"
		}
		if arena, err := stellar.NewArena(stellar.DefaultTestnetConfig(), as, ss, market); err != nil {
			logger.Error("Stellar arena: off, bad keys", "err", err)
		} else {
			arenaH = handler.NewStellarArenaHandler(arena, repository.NewArenaRepository(dbPool))
			logger.Info("Stellar arena: on", "market", market, "sponsor", arena.SponsorAddress())
		}
	} else {
		logger.Warn("Stellar arena: off, set STELLAR_ADMIN_SECRET and STELLAR_SPONSOR_SECRET")
	}

	// ── Static + docs + health ───────────────────────────────────────────
	e.Static("/static", cfg.StaticDir)
	e.File("/docs/openapi.yaml", "docs/openapi.yaml")
	e.GET("/docs", func(c echo.Context) error {
		return c.HTML(http.StatusOK, `<!doctype html><html><head><title>Callit API</title>
<meta charset="utf-8"/><meta name="viewport" content="width=device-width,initial-scale=1"/>
<style>body{margin:0}</style></head><body>
<script id="api-reference" data-url="/docs/openapi.yaml"></script>
<script src="https://cdn.jsdelivr.net/npm/@scalar/api-reference"></script>
</body></html>`)
	})
	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	})

	// ── Routes ───────────────────────────────────────────────────────────
	v1 := e.Group("/v1")
	limiter := rate.NewLimiter(rate.Limit(20), 50)
	v1.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if !limiter.Allow() {
				return c.JSON(http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
			}
			return next(c)
		}
	})

	// Public
	v1.POST("/auth/register", authH.Register)
	v1.POST("/auth/verify", authH.Verify)
	v1.POST("/auth/login", authH.Login)
	v1.GET("/markets", marketsH.List)
	v1.GET("/markets/:id", marketsH.Get)
	v1.GET("/markets/:id/trades", marketsH.Trades)
	v1.GET("/wallets/:wallet/trades", marketsH.WalletTrades)
	v1.GET("/wallets/:wallet/balances", walletBalanceH.Get)
	v1.GET("/categories", marketsH.Categories)
	v1.GET("/communities", communityH.List)
	v1.GET("/communities/:id", communityH.Get)
	v1.GET("/share/:marketId", shareCardH.Unfurl)
	v1.POST("/funding/webhook", fundingH.HandleWebhook)

	// NEAR Intents & AI Truth Consensus (NEAR Hackathon)
	v1.GET("/near/tokens", nearIntentsH.Tokens)
	v1.GET("/near/deposit/status", nearIntentsH.Status)
	v1.GET("/markets/:id/truth-consensus", truthSynthesisH.GetMarketTruthConsensus)

	// Stellar Soroban (Stellar Buildathon)
	v1.GET("/stellar/config", stellarH.Config)
	v1.GET("/stellar/health", stellarH.Health)
	v1.POST("/stellar/faucet", stellarH.Faucet)
	v1.POST("/stellar/arena/join", arenaH.Join)
	v1.GET("/stellar/arena/me", arenaH.Me)
	v1.POST("/stellar/arena/bet", arenaH.Bet)
	v1.POST("/stellar/arena/topup", arenaH.TopUp)
	v1.GET("/stellar/arena/state", arenaH.State)
	v1.POST("/stellar/arena/claim", arenaH.Claim)
	v1.GET("/stellar/arena/evidence", arenaH.Evidence)
	v1.POST("/stellar/arena/admin/resolve", arenaH.AdminResolve)
	v1.POST("/stellar/arena/admin/market", arenaH.AdminMarket)
	v1.POST("/stellar/arena/passkey/register", arenaH.PasskeyRegister)
	v1.POST("/stellar/arena/passkey/login", arenaH.PasskeyLogin)
	v1.POST("/stellar/arena/passkey/prepare", arenaH.PasskeyPrepare)
	v1.POST("/stellar/arena/passkey/submit", arenaH.PasskeySubmit)

	// Protected
	protected := v1.Group("")
	protected.Use(authmw.JWTMiddleware(cfg.JWTSecret))

	protected.GET("/me", authH.Me)
	protected.GET("/me/markets", meH.Markets)

	protected.POST("/ai/compile", marketCreateH.AICompile)
	protected.POST("/markets/create/image-upload", marketCreateH.ImageUpload)
	protected.POST("/markets/create/quote", marketCreateH.Quote)
	protected.POST("/markets/create/build", marketCreateH.Build)
	protected.POST("/markets/create/register", marketCreateH.Register)

	protected.POST("/orders/quote", orderH.Quote)
	protected.POST("/orders/build", orderH.Build)
	protected.POST("/orders/submit", orderH.Submit)
	protected.POST("/orders/verify", orderH.Verify)

	protected.GET("/positions", positionsH.Get)
	protected.POST("/claims/win", claimsH.Win)
	protected.POST("/claims/creator-fees", claimsH.CreatorFees)

	protected.POST("/trades/report", tradesH.Report)
	protected.GET("/trades/:signature", tradesH.Status)

	protected.POST("/communities", communityH.Create)
	protected.POST("/share-card", shareCardH.Render)

	protected.POST("/funding/checkout", fundingH.CreateCheckout)
	protected.GET("/funding/checkout/:reference", fundingH.GetCheckoutStatus)
	protected.GET("/funding/status", fundingH.GetCheckoutStatus)
	protected.POST("/near/deposit/quote", nearIntentsH.Quote)

	// ── Start + graceful shutdown ────────────────────────────────────────
	shutCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := e.Start(":" + cfg.AppPort); err != nil && err != http.ErrServerClosed {
			logger.Error("server error", "error", err)
		}
	}()
	logger.Info("Callit API started", "port", cfg.AppPort)

	<-shutCtx.Done()
	logger.Info("Shutdown signal received")

	graceCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := e.Shutdown(graceCtx); err != nil {
		logger.Error("shutdown error", "error", err)
	}
	logger.Info("Server exited cleanly")
}
