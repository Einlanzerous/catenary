# Catenary — Privacy Policy

_Last updated: 2026-12-27_

Catenary is a chat client for a self-hosted server. It shows nothing until you connect it to a server that you, or someone you know, runs. The developer of the app does not operate a public service and receives no data from the app.

## Data the app sends to your server

The messages, photos and voice notes you send, your read position, the name you give the device, and a sign-in credential go to the server whose address you enter, and nowhere else except as described under Notifications. The person who runs that server can read what is stored on it: Catenary does not offer end-to-end encryption. How long it is kept, and how to have it deleted, is up to them.

When you type a link into a message, the app sends that link to your server before you send the message, to ask for a preview. If previews are turned on there, the server fetches the linked page.

## Notifications

The app uses Google's Firebase Cloud Messaging, and registers with it when it starts and when you sign in, whether or not your server has notifications turned on. Google assigns the app an identifier, which the app gives to your server. If notifications are on there, your server asks Google to wake the app when there is something new. That request carries no message text, sender, conversation or count; the app then fetches the message from your server directly. Google handles the identifier under its own [privacy policy](https://policies.google.com/privacy).

## Data stored on your device

The app keeps your server's address, your sign-in credential and a copy of your conversations in its private storage. The Android app tells Android not to include any of it in cloud backups or in a transfer to another phone, so on a new phone you sign in again. Uninstalling the app removes the copy on the phone.

## What the app does not do

There are no analytics, no advertising and no tracking.

## Children

The app is not directed at children.

## Changes

Updates to this policy are posted at this address.

## Contact

Open an issue at <https://github.com/Einlanzerous/catenary/issues>.
