// The application only manages collections in its own database.
db.getSiblingDB(process.env.MONGO_DATABASE).createUser({
  user: "comm_tcp",
  pwd: process.env.MONGO_APP_PASSWORD,
  roles: [{ role: "readWrite", db: process.env.MONGO_DATABASE }]
})
