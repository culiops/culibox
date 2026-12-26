"""state.migrate: create or upgrade the app's tables in its own copy of the state file."""
import os

import sp_db


def main():
    conn = sp_db.connect(os.path.join("state", "state.db"))
    try:
        sp_db.migrate(conn)
    finally:
        conn.close()


if __name__ == "__main__":
    main()
