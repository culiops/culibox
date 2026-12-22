"""state.migrate: create or upgrade the app's tables in its own copy of the state file."""
import os

import oc_db


def main():
    conn = oc_db.connect(os.path.join("state", "state.db"))
    try:
        oc_db.migrate(conn)
    finally:
        conn.close()


if __name__ == "__main__":
    main()
