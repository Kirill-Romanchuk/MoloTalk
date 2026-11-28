package nested

import (
	_ "connectrpc.com/connect/v2"
	_ "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	_ "github.com/MoloTeam/MoloTalk/backend/internal/auth/postgres"
	_ "github.com/MoloTeam/MoloTalk/backend/internal/chat/query"
	_ "github.com/jackc/pgx/v5/pgxpool"
)
