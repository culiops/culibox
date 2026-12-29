"""state.migrate: create or upgrade the app's tables in its own copy of the state file."""
import os

import sk_db


def main():
    conn = sk_db.connect(os.path.join("state", "state.db"))
    try:
        sk_db.migrate(conn)
    finally:
        conn.close()


if __name__ == "__main__":
    main()
